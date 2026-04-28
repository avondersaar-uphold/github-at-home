package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// natsBus is the NATS+JetStream-backed Bus.
//
// Core NATS handles ephemeral fan-out (logs.*). JetStream backs durable
// streams used by events.* subjects. The stream is created on Open and is
// idempotent — repeated boots converge on the same configuration.
type natsBus struct {
	nc *nats.Conn
	js jetstream.JetStream
}

// NewNATS connects to a NATS server and ensures the JetStream EVENTS stream
// exists. The connection has reconnect enabled so transient cluster failovers
// don't terminate the bus.
func NewNATS(url string) (Bus, error) {
	if url == "" {
		return nil, errors.New("bus: NATS URL required")
	}

	nc, err := nats.Connect(url,
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2*time.Second),
		nats.Name("github-at-home"),
	)
	if err != nil {
		return nil, fmt.Errorf("bus: nats connect: %w", err)
	}

	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("bus: jetstream init: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:     StreamEvents,
		Subjects: []string{SubjectEventsPush, SubjectEventsWorkflow},
		Storage:  jetstream.FileStorage,
		Replicas: 3,
		Retention: jetstream.LimitsPolicy,
		MaxAge:   30 * 24 * time.Hour,
	}); err != nil {
		nc.Close()
		return nil, fmt.Errorf("bus: ensure events stream: %w", err)
	}

	return &natsBus{nc: nc, js: js}, nil
}

func (b *natsBus) Publish(_ context.Context, subject string, data []byte) error {
	return b.nc.Publish(subject, data)
}

func (b *natsBus) PublishDurable(ctx context.Context, subject string, data []byte) error {
	_, err := b.js.Publish(ctx, subject, data)
	return err
}

func (b *natsBus) Subscribe(subject string) (Subscription, error) {
	in := make(chan *nats.Msg, 100)
	natsSub, err := b.nc.ChanSubscribe(subject, in)
	if err != nil {
		return nil, fmt.Errorf("bus: subscribe %q: %w", subject, err)
	}
	out := make(chan Msg, 100)
	sub := &natsSubscription{sub: natsSub, in: in, out: out, done: make(chan struct{})}
	go sub.pump()
	return sub, nil
}

func (b *natsBus) Close() error {
	b.nc.Close()
	return nil
}

type natsSubscription struct {
	sub  *nats.Subscription
	in   chan *nats.Msg
	out  chan Msg
	done chan struct{}
}

func (s *natsSubscription) C() <-chan Msg { return s.out }

func (s *natsSubscription) Unsubscribe() error {
	err := s.sub.Unsubscribe()
	close(s.done)
	return err
}

// pump bridges the *nats.Msg channel to our transport-agnostic Msg channel.
// We do not close `in` (the NATS client owns it); we exit on done and let GC
// reclaim it once no producer remains.
func (s *natsSubscription) pump() {
	defer close(s.out)
	for {
		select {
		case <-s.done:
			return
		case m, ok := <-s.in:
			if !ok {
				return
			}
			select {
			case s.out <- Msg{Subject: m.Subject, Data: m.Data}:
			default:
				// Drop on slow consumer; matches the prior LogBroker behavior
				// and the bounded-buffer contract documented on Subscription.
			}
		}
	}
}
