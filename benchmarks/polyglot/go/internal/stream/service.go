// Package stream implements the stream scenario: emit a fixed number of frames
// through a caller-supplied sink, stopping the moment the client cancels or the
// sink fails.
package stream

import (
	"context"
	"errors"

	benchv1 "github.com/frostloom/my-market/benchmarks/polyglot/gen"
)

// Config is intentionally empty today; it exists so the constructor matches the
// other services and future knobs (frame delay, backpressure window) have a
// home. An unused struct is clearer than a variadic signature.
type Config struct{}

type Service struct{}

func New(Config) *Service { return &Service{} }

// Sink receives one frame at a time. Returning an error stops the stream and is
// surfaced to the caller unchanged.
type Sink func(*benchv1.Chunk) error

// Stream emits req.Chunks frames of req.ChunkBytes bytes each, in index order.
// It checks ctx before every send so a cancelled client ends the stream at once
// rather than after the remaining frames.
func (s *Service) Stream(ctx context.Context, req *benchv1.StreamRequest, send Sink) error {
	if send == nil {
		return errors.New("stream: sink required")
	}
	if req.GetChunks() < 0 || req.GetChunkBytes() < 0 {
		return errors.New("stream: chunks and chunk_bytes must be non-negative")
	}
	payload := make([]byte, req.GetChunkBytes())
	for i := int32(0); i < req.GetChunks(); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := &benchv1.Chunk{Index: i, Payload: payload}
		if err := send(chunk); err != nil {
			return err
		}
	}
	return nil
}
