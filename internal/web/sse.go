package web

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/nektos/github-at-home/internal/bus"
	"github.com/nektos/github-at-home/internal/store"
	log "github.com/sirupsen/logrus"
)

// LogBroker bridges the message bus to the web SSE handler. Per-job log
// entries are published on bus.LogSubject(jobID) by the gRPC server when an
// agent streams them; the web SSE handler subscribes here and receives a
// decoded *store.LogEntry per message.
//
// The broker keeps a map from the chan we hand the SSE handler back to the
// underlying bus.Subscription, so Unsubscribe can tear both down. It does
// not retain any cross-replica state — the bus is the source of truth.
type LogBroker struct {
	bus bus.Bus

	mu   sync.Mutex
	subs map[chan *store.LogEntry]*brokerSub
}

type brokerSub struct {
	sub  bus.Subscription
	stop chan struct{}
}

// NewLogBroker returns a broker that fans bus messages out to local SSE
// subscribers. Pass the same bus instance handed to the gRPC server so
// publishes and subscribes meet on the same subjects.
func NewLogBroker(b bus.Bus) *LogBroker {
	return &LogBroker{
		bus:  b,
		subs: make(map[chan *store.LogEntry]*brokerSub),
	}
}

// Subscribe returns a buffered channel of log entries for a job. The channel
// is closed by Unsubscribe; callers must always call Unsubscribe to release
// the underlying bus subscription.
func (b *LogBroker) Subscribe(jobID string) chan *store.LogEntry {
	ch := make(chan *store.LogEntry, 100)

	sub, err := b.bus.Subscribe(bus.LogSubject(jobID))
	if err != nil {
		log.WithError(err).WithField("job_id", jobID).Warn("log broker: bus subscribe failed")
		close(ch)
		return ch
	}

	bs := &brokerSub{sub: sub, stop: make(chan struct{})}
	b.mu.Lock()
	b.subs[ch] = bs
	b.mu.Unlock()

	go func() {
		for {
			select {
			case <-bs.stop:
				return
			case msg, ok := <-sub.C():
				if !ok {
					return
				}
				var entry store.LogEntry
				if err := json.Unmarshal(msg.Data, &entry); err != nil {
					log.WithError(err).Warn("log broker: decode log entry")
					continue
				}
				select {
				case ch <- &entry:
				default:
					// SSE consumer is slow; drop. Same posture as before —
					// historical logs are still recoverable from the store.
				}
			}
		}
	}()

	return ch
}

// Unsubscribe tears down the bus subscription and closes the channel returned
// by Subscribe. Safe to call once per channel; subsequent calls are no-ops.
func (b *LogBroker) Unsubscribe(_ string, ch chan *store.LogEntry) {
	b.mu.Lock()
	bs, ok := b.subs[ch]
	if !ok {
		b.mu.Unlock()
		return
	}
	delete(b.subs, ch)
	b.mu.Unlock()

	_ = bs.sub.Unsubscribe()
	close(bs.stop)
	close(ch)
}

// PublishLogEntry encodes entry and publishes it on the per-job log subject.
// Used by callers that have a store-shaped entry already (the gRPC server
// after persisting); they don't need to know the wire format.
func PublishLogEntry(b bus.Bus, entry *store.LogEntry) {
	data, err := json.Marshal(entry)
	if err != nil {
		log.WithError(err).Warn("log broker: encode log entry")
		return
	}
	if err := b.Publish(context.Background(), bus.LogSubject(entry.JobID), data); err != nil {
		log.WithError(err).Warn("log broker: publish")
	}
}
