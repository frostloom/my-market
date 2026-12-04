package bench;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import bench.v1.StreamRequest;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.Callable;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.ValueSource;

/**
 * The stream must emit exactly the requested frames in order for a fast reader,
 * and must stop promptly when the client cancels mid-stream.
 */
class StreamServiceTest {

    private static List<ChunkView> collect(StreamService svc, StreamRequest req) throws Exception {
        List<ChunkView> out = new ArrayList<>();
        svc.stream(req, chunk -> {
            out.add(new ChunkView(chunk.getIndex(), chunk.getPayload().size()));
            return true;
        });
        return out;
    }

    record ChunkView(int index, int bytes) {}

    @ParameterizedTest
    @ValueSource(strings = {"platform", "virtual"})
    void emitsExactChunksInOrder(String threadModel) throws Exception {
        StreamService svc = new StreamService();
        StreamRequest req = StreamRequest.newBuilder().setActivityId(1).setChunks(5).setChunkBytes(128).build();
        List<ChunkView> chunks = on(threadModel, () -> collect(svc, req));
        assertEquals(5, chunks.size());
        for (int i = 0; i < chunks.size(); i++) {
            assertEquals(i, chunks.get(i).index(), "chunk " + i + " index");
            assertEquals(128, chunks.get(i).bytes(), "chunk " + i + " payload");
        }
    }

    /**
     * A cancelled client ends the stream quickly instead of running to
     * completion — the leak the scenario exists to catch.
     */
    @Test
    void stopsOnCancel() throws Exception {
        StreamService svc = new StreamService();
        StreamRequest req = StreamRequest.newBuilder().setActivityId(2).setChunks(1_000_000).setChunkBytes(64).build();
        AtomicBoolean cancelled = new AtomicBoolean();
        // Simulate a slow client: the sink refuses the first chunk, which is the
        // cancellation signal. The stream must return well before the million
        // frames are produced.
        try (ExecutorService pool = Executors.newSingleThreadExecutor()) {
            Future<Void> f = pool.submit(() -> {
                svc.stream(req, chunk -> {
                    cancelled.set(true);
                    return false;
                });
                return null;
            });
            f.get(2, TimeUnit.SECONDS);
        }
        assertTrue(cancelled.get(), "stream never reached the sink");
    }

    /** A failing sink stops the stream and surfaces the error rather than looping. */
    @Test
    void propagatesSendError() {
        StreamService svc = new StreamService();
        StreamRequest req = StreamRequest.newBuilder().setActivityId(3).setChunks(100).setChunkBytes(8).build();
        Exception sentinel = new Exception("sink closed");
        Exception thrown = assertThrows(Exception.class, () -> svc.stream(req, chunk -> {
            throw sentinel;
        }));
        assertEquals(sentinel, thrown);
    }

    private <T> T on(String threadModel, Callable<T> task) throws Exception {
        if (threadModel.equals("virtual")) {
            try (ExecutorService pool = Executors.newVirtualThreadPerTaskExecutor()) {
                return pool.submit(task).get();
            }
        }
        return task.call();
    }
}
