package leader

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalElector_invokesOnLeadOnceAndCancelsWithCtx(t *testing.T) {
	var (
		callCount    atomic.Int32
		gotLeadCtx   atomic.Pointer[context.Context]
		onLeadEntered = make(chan struct{})
		onLeadReturned = make(chan struct{})
	)

	parentCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	e := NewLocal()
	runErr := make(chan error, 1)
	go func() {
		runErr <- e.Run(parentCtx, func(leadCtx context.Context) {
			callCount.Add(1)
			ctxCopy := leadCtx
			gotLeadCtx.Store(&ctxCopy)
			close(onLeadEntered)
			<-leadCtx.Done()
			close(onLeadReturned)
		})
	}()

	// OnLead should fire promptly.
	select {
	case <-onLeadEntered:
	case <-time.After(time.Second):
		t.Fatal("OnLead was not invoked")
	}

	if got := callCount.Load(); got != 1 {
		t.Errorf("call count = %d, want 1", got)
	}
	if leadPtr := gotLeadCtx.Load(); leadPtr == nil {
		t.Fatal("leadCtx not captured")
	} else if (*leadPtr).Err() != nil {
		t.Errorf("leadCtx canceled before parent ctx; err=%v", (*leadPtr).Err())
	}

	// Cancel the parent — leadCtx should also cancel and OnLead should
	// return.
	cancel()

	select {
	case <-onLeadReturned:
	case <-time.After(time.Second):
		t.Fatal("OnLead did not return after parent ctx canceled")
	}

	select {
	case err := <-runErr:
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Errorf("Run returned err=%v; want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return")
	}

	// OnLead must not be invoked again after Run exits.
	if got := callCount.Load(); got != 1 {
		t.Errorf("call count after exit = %d, want 1", got)
	}
}
