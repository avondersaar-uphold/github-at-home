package bus

import (
	"context"
	"testing"
	"time"
)

// TestMemBus_PubSub is the contract test for Bus implementations. The NATS
// impl needs a running server, so it is exercised by an integration test
// elsewhere; this file pins the in-memory contract that scheduler/web rely
// on in unit tests.
func TestMemBus_PubSub(t *testing.T) {
	b := NewMem()
	t.Cleanup(func() { _ = b.Close() })

	sub, err := b.Subscribe("logs.job-1")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	if err := b.Publish(ctx, "logs.job-1", []byte("hello")); err != nil {
		t.Fatalf("publish: %v", err)
	}

	select {
	case msg := <-sub.C():
		if msg.Subject != "logs.job-1" {
			t.Errorf("subject: got %q want logs.job-1", msg.Subject)
		}
		if string(msg.Data) != "hello" {
			t.Errorf("data: got %q want hello", msg.Data)
		}
	case <-ctx.Done():
		t.Fatal("did not receive message")
	}
}

// TestMemBus_NoCrossSubject confirms exact-match: a publish on logs.job-2
// should not reach a subscriber on logs.job-1. NATS wildcards aren't
// emulated by mem, but exact match must hold.
func TestMemBus_NoCrossSubject(t *testing.T) {
	b := NewMem()
	t.Cleanup(func() { _ = b.Close() })

	sub, _ := b.Subscribe("logs.job-1")
	defer sub.Unsubscribe()

	_ = b.Publish(context.Background(), "logs.job-2", []byte("nope"))

	select {
	case msg := <-sub.C():
		t.Fatalf("unexpected delivery: %s / %s", msg.Subject, msg.Data)
	case <-time.After(20 * time.Millisecond):
	}
}

// TestMemBus_Unsubscribe verifies that Unsubscribe stops delivery and closes
// the channel.
func TestMemBus_Unsubscribe(t *testing.T) {
	b := NewMem()
	t.Cleanup(func() { _ = b.Close() })

	sub, _ := b.Subscribe("logs.job-1")
	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe: %v", err)
	}

	if _, ok := <-sub.C(); ok {
		t.Fatal("channel should be closed after unsubscribe")
	}

	// A subsequent publish must not panic — it just has no subscribers.
	if err := b.Publish(context.Background(), "logs.job-1", []byte("after")); err != nil {
		t.Fatalf("publish post-unsub: %v", err)
	}
}

// TestMemBus_PublishDurableEqualsPublish documents the mem-impl posture:
// durable and non-durable behave identically. Callers that need real
// durability must use the NATS impl.
func TestMemBus_PublishDurableEqualsPublish(t *testing.T) {
	b := NewMem()
	t.Cleanup(func() { _ = b.Close() })

	sub, _ := b.Subscribe("events.push")
	defer sub.Unsubscribe()

	_ = b.PublishDurable(context.Background(), "events.push", []byte("p1"))

	select {
	case msg := <-sub.C():
		if string(msg.Data) != "p1" {
			t.Errorf("got %q", msg.Data)
		}
	case <-time.After(50 * time.Millisecond):
		t.Fatal("durable publish did not deliver to live subscriber")
	}
}

// TestPublishWorkflowEvent_RoundTrip exercises the helper used by the
// scheduler. A nil bus is a no-op; a real bus delivers a decodable payload.
func TestPublishWorkflowEvent_RoundTrip(t *testing.T) {
	if err := PublishWorkflowEvent(context.Background(), nil, WorkflowEvent{Kind: WorkflowKindQueued}); err != nil {
		t.Fatalf("nil bus should be a no-op: %v", err)
	}

	b := NewMem()
	t.Cleanup(func() { _ = b.Close() })

	sub, _ := b.Subscribe(WorkflowEventSubject(WorkflowKindQueued))
	defer sub.Unsubscribe()

	if err := PublishWorkflowEvent(context.Background(), b, WorkflowEvent{
		Kind:  WorkflowKindQueued,
		RunID: "run-1",
		JobID: "job-1",
	}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	select {
	case msg := <-sub.C():
		if msg.Subject != WorkflowEventSubject(WorkflowKindQueued) {
			t.Errorf("subject %q", msg.Subject)
		}
		if len(msg.Data) == 0 {
			t.Error("empty data")
		}
	case <-time.After(50 * time.Millisecond):
		t.Fatal("no delivery")
	}
}
