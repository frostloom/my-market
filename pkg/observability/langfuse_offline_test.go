package observability

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A Langfuse that stops answering must cost trace visibility, not a chat turn.
//
// The constraint is in the plan's Global Constraints: the observability stack
// must not block online business. The export runs on the processor's own
// goroutine with its own deadline, so the code that records a turn should never
// wait on it — but "should" is what this test replaces with a measurement: the
// receiver below accepts the request and never answers, which is what a
// blackholed Langfuse looks like, and recording a turn is timed against a
// budget far below the export timeout.
func TestAnUnresponsiveLangfuseDoesNotBlockTheTurn(t *testing.T) {
	// The handler is bounded by its own release, not only by the client's
	// cancellation: httptest.Server.Close waits for in-flight requests, so a
	// handler that only watches the request context can hang the whole test.
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}))
	defer server.Close()
	defer close(release)

	cfg := enabled(server.URL)
	// The default export deadline. Long enough that a synchronous export would
	// be unmistakable against the 500 ms budget below, short enough that the
	// flush at the end actually reaches the timeout and records the failure.
	cfg.ExportTimeout = 2 * time.Second
	observer, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("new observer: %v", err)
	}

	started := time.Now()
	ctx, turn := observer.StartTurn(context.Background(), "model")
	_, span := Start(ctx, "synthetic.blocked", "tool")
	span.End(nil)
	turn.End(http.StatusOK, Summary{})
	elapsed := time.Since(started)

	if elapsed > 500*time.Millisecond {
		t.Fatalf("recording a turn took %v with an unresponsive receiver; the export is on the request path", elapsed)
	}

	// The failure has to stay visible rather than vanish: an exporter that is
	// silently dropping traces is worse than one that is loudly failing.
	// Longer than the export deadline, so the flush observes the timed-out
	// export rather than racing it.
	flushCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := observer.ForceFlush(flushCtx); err == nil {
		t.Fatal("an unresponsive receiver reported a successful flush")
	}
	stats := observer.Stats()
	if stats.Failed == 0 && stats.QueueDepth == 0 {
		t.Fatalf("nothing records the failure: %+v", stats)
	}
	// Shutdown is bounded so a stuck export cannot hold the test: the point is
	// that the request path never waits, not that shutdown is fast.
	shutdownCtx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	_ = observer.Shutdown(shutdownCtx)
}
