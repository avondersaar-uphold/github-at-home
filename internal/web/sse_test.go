package web

import (
	"testing"
	"time"

	"github.com/nektos/github-at-home/internal/bus"
	"github.com/nektos/github-at-home/internal/store"
)

// TestLogBroker_DeliversFromBus exercises the full path: a bus publish on
// logs.<jobID> reaches the channel returned by Subscribe, decoded back to a
// store.LogEntry. This is what makes Phase 3's cross-replica SSE work; the
// in-memory bus stands in for NATS for the unit test.
func TestLogBroker_DeliversFromBus(t *testing.T) {
	b := bus.NewMem()
	t.Cleanup(func() { _ = b.Close() })

	broker := NewLogBroker(b)

	ch := broker.Subscribe("job-1")
	t.Cleanup(func() { broker.Unsubscribe("job-1", ch) })

	want := &store.LogEntry{
		JobID:      "job-1",
		LineNumber: 42,
		Timestamp:  time.Now().UTC().Truncate(time.Second),
		Message:    "hello",
	}
	PublishLogEntry(b, want)

	select {
	case got, ok := <-ch:
		if !ok {
			t.Fatal("channel closed before delivery")
		}
		if got.JobID != want.JobID || got.LineNumber != want.LineNumber || got.Message != want.Message {
			t.Errorf("got %+v, want %+v", got, want)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("did not receive log entry from bus")
	}
}

// TestLogBroker_UnsubscribeStopsDelivery confirms that after Unsubscribe the
// broker drops the bus subscription — a subsequent publish on the same
// subject should not appear on a new channel unless that channel is
// resubscribed.
func TestLogBroker_UnsubscribeStopsDelivery(t *testing.T) {
	b := bus.NewMem()
	t.Cleanup(func() { _ = b.Close() })

	broker := NewLogBroker(b)
	ch := broker.Subscribe("job-1")

	broker.Unsubscribe("job-1", ch)

	if _, ok := <-ch; ok {
		t.Fatal("channel should be closed after Unsubscribe")
	}

	// Sanity: a fresh subscribe still works after the prior teardown.
	ch2 := broker.Subscribe("job-1")
	defer broker.Unsubscribe("job-1", ch2)

	PublishLogEntry(b, &store.LogEntry{JobID: "job-1", Message: "after-resubscribe"})

	select {
	case got, ok := <-ch2:
		if !ok || got.Message != "after-resubscribe" {
			t.Errorf("unexpected delivery: %+v ok=%v", got, ok)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("resubscribe did not deliver")
	}
}

// TestLogBroker_OtherJobsNotDelivered guards against a subject-prefix bug:
// a publish for job-2 must not show up on a job-1 subscriber.
func TestLogBroker_OtherJobsNotDelivered(t *testing.T) {
	b := bus.NewMem()
	t.Cleanup(func() { _ = b.Close() })

	broker := NewLogBroker(b)
	ch := broker.Subscribe("job-1")
	t.Cleanup(func() { broker.Unsubscribe("job-1", ch) })

	PublishLogEntry(b, &store.LogEntry{JobID: "job-2", Message: "wrong"})

	select {
	case msg := <-ch:
		t.Fatalf("unexpected delivery for job-1 subscriber: %+v", msg)
	case <-time.After(50 * time.Millisecond):
	}
}

