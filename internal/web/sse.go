package web

import (
	"sync"

	"github.com/nektos/github-at-home/internal/store"
)

// LogBroker provides pub/sub for log entries per job ID.
type LogBroker struct {
	mu          sync.RWMutex
	subscribers map[string][]chan *store.LogEntry
}

// NewLogBroker creates a new log broker.
func NewLogBroker() *LogBroker {
	return &LogBroker{
		subscribers: make(map[string][]chan *store.LogEntry),
	}
}

// Subscribe creates a channel for receiving log entries for a job.
func (b *LogBroker) Subscribe(jobID string) chan *store.LogEntry {
	b.mu.Lock()
	defer b.mu.Unlock()

	ch := make(chan *store.LogEntry, 100)
	b.subscribers[jobID] = append(b.subscribers[jobID], ch)
	return ch
}

// Unsubscribe removes a subscription channel.
func (b *LogBroker) Unsubscribe(jobID string, ch chan *store.LogEntry) {
	b.mu.Lock()
	defer b.mu.Unlock()

	subs := b.subscribers[jobID]
	for i, c := range subs {
		if c == ch {
			b.subscribers[jobID] = append(subs[:i], subs[i+1:]...)
			close(ch)
			break
		}
	}
}

// Publish sends a log entry to all subscribers for a job.
func (b *LogBroker) Publish(entry *store.LogEntry) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	subs := b.subscribers[entry.JobID]
	for _, ch := range subs {
		select {
		case ch <- entry:
		default:
			// Drop if subscriber is slow
		}
	}
}
