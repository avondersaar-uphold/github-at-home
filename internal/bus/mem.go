package bus

import (
	"context"
	"errors"
	"sync"
)

// memBus is an in-process Bus for tests and Tier-0 dev. No durability, no
// wildcard matching — exact subject match only. Drops on slow consumers,
// matching the NATS ChanSubscribe overflow behavior.
type memBus struct {
	mu     sync.RWMutex
	subs   map[string][]*memSub
	closed bool
}

// NewMem returns an in-memory Bus. Safe for concurrent use.
func NewMem() Bus {
	return &memBus{subs: make(map[string][]*memSub)}
}

func (b *memBus) Publish(_ context.Context, subject string, data []byte) error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return ErrClosed
	}
	cp := append([]byte(nil), data...)
	for _, s := range b.subs[subject] {
		select {
		case s.ch <- Msg{Subject: subject, Data: cp}:
		default:
		}
	}
	return nil
}

func (b *memBus) PublishDurable(ctx context.Context, subject string, data []byte) error {
	return b.Publish(ctx, subject, data)
}

func (b *memBus) Subscribe(subject string) (Subscription, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, ErrClosed
	}
	sub := &memSub{
		bus:     b,
		subject: subject,
		ch:      make(chan Msg, 100),
	}
	b.subs[subject] = append(b.subs[subject], sub)
	return sub, nil
}

func (b *memBus) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	for _, list := range b.subs {
		for _, s := range list {
			s.closeOnce.Do(func() { close(s.ch) })
		}
	}
	b.subs = nil
	return nil
}

type memSub struct {
	bus       *memBus
	subject   string
	ch        chan Msg
	closeOnce sync.Once
}

func (s *memSub) C() <-chan Msg { return s.ch }

func (s *memSub) Unsubscribe() error {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	list := s.bus.subs[s.subject]
	for i, candidate := range list {
		if candidate == s {
			s.bus.subs[s.subject] = append(list[:i], list[i+1:]...)
			s.closeOnce.Do(func() { close(s.ch) })
			return nil
		}
	}
	return nil
}

// ErrClosed is returned by Publish/Subscribe after Close.
var ErrClosed = errors.New("bus: closed")
