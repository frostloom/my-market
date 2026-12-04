package bench;

import bench.v1.Chunk;
import bench.v1.StreamRequest;

/**
 * The stream scenario: emit a fixed number of frames through a caller-supplied
 * sink, stopping the moment the client cancels or the sink fails.
 */
public final class StreamService {

    /**
     * Receives one frame at a time. Returning false (or throwing) stops the
     * stream; a thrown exception is surfaced to the caller unchanged.
     */
    @FunctionalInterface
    public interface Sink {
        boolean accept(Chunk chunk) throws Exception;
    }

    /**
     * Emits {@code req.chunks} frames of {@code req.chunkBytes} bytes each, in
     * index order. Checks the thread's interrupt status before every send so a
     * cancelled client ends the stream at once rather than after the remaining
     * frames.
     */
    public void stream(StreamRequest req, Sink sink) throws Exception {
        if (sink == null) {
            throw new IllegalArgumentException("stream: sink required");
        }
        if (req.getChunks() < 0 || req.getChunkBytes() < 0) {
            throw new IllegalArgumentException("stream: chunks and chunk_bytes must be non-negative");
        }
        byte[] payload = new byte[req.getChunkBytes()];
        for (int i = 0; i < req.getChunks(); i++) {
            if (Thread.currentThread().isInterrupted()) {
                throw new InterruptedException("stream: cancelled");
            }
            Chunk chunk = Chunk.newBuilder().setIndex(i).setPayload(com.google.protobuf.ByteString.copyFrom(payload)).build();
            if (!sink.accept(chunk)) {
                return;
            }
        }
    }
}
