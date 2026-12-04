package main

import (
	"sync"
	"testing"
	"time"
)

// TestTask6b2bFix1WorkerErrorCapacityCoversAllSenders proves the shutdown error
// channel is sized for every terminal sender: 7 base workers + optional relay +
// 3 managed workers + 3 deadline workers + HTTP = up to 15, so all can deliver
// without blocking wg.Wait.
func TestTask6b2bFix1WorkerErrorCapacityCoversAllSenders(t *testing.T) {
	for _, tc := range []struct {
		managed, relay, deadline bool
		want                     int
	}{
		{false, false, false, 8}, // 7 base + HTTP
		{false, true, false, 9},  // + relay
		{true, false, false, 11}, // + 3 managed
		{true, true, false, 12},  // + relay + 3 managed
		{true, true, true, 15},   // + 3 deadline workers
		{true, false, true, 14},  // deadline workers without the prepare relay
	} {
		if got := workerErrorCapacity(tc.managed, tc.relay, tc.deadline); got != tc.want {
			t.Errorf("workerErrorCapacity(managed=%v, relay=%v, deadline=%v)=%d want %d", tc.managed, tc.relay, tc.deadline, got, tc.want)
		}
	}
}

// TestTask6b2bFix1ErrChannelAllSendersDrain proves the production capacity lets
// all 15 senders deliver and the wait group finish without draining the channel
// first (the shutdown deadlock the review found).
func TestTask6b2bFix1ErrChannelAllSendersDrain(t *testing.T) {
	const senders = 15
	errs := make(chan error, workerErrorCapacity(true, true, true))
	if cap(errs) < senders {
		t.Fatalf("capacity=%d < senders=%d", cap(errs), senders)
	}
	var wg sync.WaitGroup
	wg.Add(senders)
	for i := 0; i < senders; i++ {
		go func() {
			defer wg.Done()
			errs <- nil
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("senders blocked: capacity too small")
	}
	if len(errs) != senders {
		t.Fatalf("drained=%d want %d", len(errs), senders)
	}
}
