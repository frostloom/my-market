package stream_test

// RED first: the stream must emit exactly the requested frames in order for a
// fast reader, and must stop promptly when the client cancels mid-stream.

import (
	"context"
	"errors"
	"testing"
	"time"

	benchv1 "github.com/frostloom/my-market/benchmarks/polyglot/gen"
	"github.com/frostloom/my-market/benchmarks/polyglot/go/internal/stream"
)

func collect(t *testing.T, svc *stream.Service, req *benchv1.StreamRequest) []*benchv1.Chunk {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ch := make(chan *benchv1.Chunk, req.GetChunks())
	errc := make(chan error, 1)
	go func() { errc <- svc.Stream(ctx, req, func(c *benchv1.Chunk) error { ch <- c; return nil }) }()
	// The sink buffers every chunk before returning, so read them all first and
	// only then look at the stream's error. Selecting on errc here would race the
	// buffered sends and report a false "ended early".
	var out []*benchv1.Chunk
	for i := 0; i < int(req.GetChunks()); i++ {
		out = append(out, <-ch)
	}
	if err := <-errc; err != nil {
		t.Fatalf("stream: %v", err)
	}
	return out
}

func TestStreamEmitsExactChunksInOrder(t *testing.T) {
	svc := stream.New(stream.Config{})
	req := &benchv1.StreamRequest{ActivityId: 1, Chunks: 5, ChunkBytes: 128}
	chunks := collect(t, svc, req)
	if len(chunks) != 5 {
		t.Fatalf("chunks = %d, want 5", len(chunks))
	}
	for i, c := range chunks {
		if c.GetIndex() != int32(i) {
			t.Fatalf("chunk %d index = %d", i, c.GetIndex())
		}
		if len(c.GetPayload()) != 128 {
			t.Fatalf("chunk %d payload = %d bytes, want 128", i, len(c.GetPayload()))
		}
	}
}

// TestStreamStopsOnCancel proves a cancelled client ends the stream quickly
// instead of running to completion — the leak the scenario exists to catch.
func TestStreamStopsOnCancel(t *testing.T) {
	svc := stream.New(stream.Config{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- svc.Stream(ctx, &benchv1.StreamRequest{ActivityId: 2, Chunks: 1_000_000, ChunkBytes: 64}, func(*benchv1.Chunk) error {
			// Simulate a slow client: cancel after the first chunk.
			cancel()
			return nil
		})
	}()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("stream error = %v, want context.Canceled or nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not stop after cancel")
	}
}

// TestStreamPropagatesSendError proves a failing sink stops the stream and
// surfaces the error rather than looping forever.
func TestStreamPropagatesSendError(t *testing.T) {
	svc := stream.New(stream.Config{})
	sentinel := errors.New("sink closed")
	err := svc.Stream(context.Background(), &benchv1.StreamRequest{ActivityId: 3, Chunks: 100, ChunkBytes: 8}, func(*benchv1.Chunk) error {
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("stream error = %v, want %v", err, sentinel)
	}
}
