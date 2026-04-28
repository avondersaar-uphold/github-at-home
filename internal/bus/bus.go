// Package bus is the async message-bus seam for github-at-home.
//
// One Bus interface, two implementations:
//
//   - NATS+JetStream in production (see nats.go). Backs SSE log fanout across
//     replicas (Phase 3 depends on this), workflow lifecycle events, and the
//     git replication signal channel that Phase 5 will use.
//   - In-memory fake (see mem.go) for unit tests and Tier-0 dev. No NATS
//     server required.
//
// Selection happens in factory.go via Open(Config{URL, LocalDev}). Empty URL
// in a non-localdev binary is an error: we refuse to silently start with
// log fanout that doesn't survive a restart.
package bus

import "context"

// Bus is the contract every implementation satisfies.
//
// Publish is best-effort, fire-and-forget — appropriate for ephemeral fan-out
// like logs.{job_id} where a missed message is recoverable from the store.
//
// PublishDurable goes to a JetStream-backed stream when available. Use for
// events.* subjects where late subscribers may want replay, or where a
// consumer outage must not drop messages. The mem impl treats both the same;
// callers must not depend on durability when running against mem.
//
// Subscribe returns a Subscription delivering messages whose subject matches
// the given pattern. NATS wildcards (* single-token, > multi-token) are
// supported by the NATS impl; the mem impl supports exact match only.
type Bus interface {
	Publish(ctx context.Context, subject string, data []byte) error
	PublishDurable(ctx context.Context, subject string, data []byte) error
	Subscribe(subject string) (Subscription, error)
	Close() error
}

// Subscription is a live consumer of bus messages.
//
// Implementations buffer a bounded number of messages; on overflow they drop,
// matching the prior in-process LogBroker behavior. Callers that cannot
// tolerate drops should use PublishDurable + a JetStream pull consumer
// (not yet exposed; add when a caller needs it).
type Subscription interface {
	C() <-chan Msg
	Unsubscribe() error
}

// Msg is a delivered bus message. Data is owned by the receiver; implementations
// must hand over a copy if their underlying transport reuses buffers.
type Msg struct {
	Subject string
	Data    []byte
}
