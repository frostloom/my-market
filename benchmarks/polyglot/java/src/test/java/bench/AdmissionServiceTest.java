package bench;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import bench.v1.ReserveCode;
import bench.v1.ReserveReply;
import bench.v1.ReserveRequest;
import io.lettuce.core.ClientOptions;
import io.lettuce.core.RedisClient;
import io.lettuce.core.api.StatefulRedisConnection;
import io.lettuce.core.api.sync.RedisCommands;
import io.lettuce.core.support.ConnectionPoolSupport;
import org.apache.commons.pool2.impl.GenericObjectPool;
import org.apache.commons.pool2.impl.GenericObjectPoolConfig;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.Callable;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.ValueSource;

/**
 * The Java admission adapter must produce exactly the codes the Go adapter does
 * for the same inputs, under both platform threads and virtual threads. The
 * parameterised variants exist because a fair comparison cannot use one thread
 * model on one side and the other on the other.
 *
 * <p>These tests need a Redis the adapter can reach; they read BENCH_REDIS_ADDR
 * and skip when it is unset, the same contract the Go integration tests use.
 */
class AdmissionServiceTest {

    private RedisClient client;
    private StatefulRedisConnection<String, String> connection;
    private AdmissionService service;
    private GenericObjectPool<StatefulRedisConnection<String, String>> pool;

    @BeforeEach
    void setUp() throws Exception {
        String addr = System.getenv("BENCH_REDIS_ADDR");
        org.junit.jupiter.api.Assumptions.assumeTrue(addr != null && !addr.isBlank(),
                "BENCH_REDIS_ADDR not set: admission integration test disabled");
        client = RedisClient.create("redis://" + addr);
        client.setOptions(ClientOptions.builder().autoReconnect(false).build());
        connection = client.connect();
        RedisCommands<String, String> sync = connection.sync();
        sync.flushall();
        Path lua = Path.of("../lua/reserve.lua");
        // The service borrows a connection per call and closes it when done, so
        // the test must hand it a source that survives close — a pool, exactly
        // as the production adapter does. Passing the shared connection would
        // work for one call and then fail with "Connection is closed".
        GenericObjectPool<StatefulRedisConnection<String, String>> pool =
                ConnectionPoolSupport.createGenericObjectPool(client::connect,
                        new GenericObjectPoolConfig<>() {{
                            setMaxTotal(8);
                            setMaxIdle(8);
                        }});
        this.pool = pool;
        service = new AdmissionService(() -> {
            try {
                return pool.borrowObject();
            } catch (Exception e) {
                throw new IllegalStateException(e);
            }
        }, Files.readString(lua), "bench:");
    }

    @AfterEach
    void tearDown() {
        if (pool != null) {
            pool.close();
        }
        if (connection != null) {
            connection.close();
        }
        if (client != null) {
            client.shutdown();
        }
    }

    private void seed(long activityId, int stock) {
        RedisCommands<String, String> sync = connection.sync();
        sync.hset("bench:meta:" + activityId, java.util.Map.of(
                "status", "2", "start_at_ms", "0", "end_at_ms", "9223372036854775807"));
        sync.set("bench:stock:" + activityId, Integer.toString(stock));
    }

    private ReserveRequest request(String id, long activity, long tenant) {
        return ReserveRequest.newBuilder().setRequestId(id).setActivityId(activity).setTenantId(tenant).build();
    }

    @ParameterizedTest
    @ValueSource(strings = {"platform", "virtual"})
    void reserveGrantsOneUnitAndReportsRemain(String threadModel) throws Exception {
        seed(1, 2);
        ReserveReply reply = on(threadModel, () -> service.reserve(request("req-1", 1, 1001)));
        assertEquals(ReserveCode.RESERVE_OK, reply.getCode());
        assertNotEquals("", reply.getVoucher());
        assertEquals(1, reply.getRemain());
        assertEquals("1", connection.sync().get("bench:stock:1"));
    }

    @ParameterizedTest
    @ValueSource(strings = {"platform", "virtual"})
    void reserveRejectsDuplicateBuyer(String threadModel) throws Exception {
        seed(2, 5);
        ReserveReply first = on(threadModel, () -> service.reserve(request("req-a", 2, 2001)));
        assertEquals(ReserveCode.RESERVE_OK, first.getCode());
        ReserveReply second = on(threadModel, () -> service.reserve(request("req-b", 2, 2001)));
        assertEquals(ReserveCode.RESERVE_DUPLICATE, second.getCode());
        assertEquals("", second.getVoucher());
        assertEquals("4", connection.sync().get("bench:stock:2"));
    }

    @ParameterizedTest
    @ValueSource(strings = {"platform", "virtual"})
    void reserveReplayReturnsOriginalVoucher(String threadModel) throws Exception {
        seed(3, 5);
        ReserveReply first = on(threadModel, () -> service.reserve(request("req-same", 3, 3001)));
        assertEquals(ReserveCode.RESERVE_OK, first.getCode());
        ReserveReply replay = on(threadModel, () -> service.reserve(request("req-same", 3, 3001)));
        assertEquals(ReserveCode.RESERVE_OK, replay.getCode());
        assertEquals(first.getVoucher(), replay.getVoucher());
        assertTrue(replay.getReplayed(), "replay not flagged");
        assertEquals("4", connection.sync().get("bench:stock:3"));
    }

    @ParameterizedTest
    @ValueSource(strings = {"platform", "virtual"})
    void reserveSoldOutAndNotOpen(String threadModel) throws Exception {
        seed(4, 0);
        ReserveReply soldOut = on(threadModel, () -> service.reserve(request("r", 4, 4001)));
        assertEquals(ReserveCode.RESERVE_SOLD_OUT, soldOut.getCode());

        seed(5, 1);
        connection.sync().hset("bench:meta:5", "status", "1");
        ReserveReply notOpen = on(threadModel, () -> service.reserve(request("r", 5, 5001)));
        assertEquals(ReserveCode.RESERVE_NOT_OPEN, notOpen.getCode());
        assertEquals("1", connection.sync().get("bench:stock:5"));
    }

    @ParameterizedTest
    @ValueSource(strings = {"platform", "virtual"})
    void concurrentBuyersNeverOversell(String threadModel) throws Exception {
        seed(6, 1);
        int buyers = 64;
        ExecutorService pool = threadModel.equals("virtual")
                ? Executors.newVirtualThreadPerTaskExecutor()
                : Executors.newFixedThreadPool(buyers);
        try {
            List<Callable<ReserveReply>> tasks = new ArrayList<>();
            for (int i = 0; i < buyers; i++) {
                final int n = i;
                tasks.add(() -> service.reserve(request("req-" + n, 6, 6000 + n)));
            }
            long ok = 0;
            long soldOut = 0;
            for (Future<ReserveReply> f : pool.invokeAll(tasks)) {
                ReserveReply r = f.get();
                if (r.getCode() == ReserveCode.RESERVE_OK) {
                    ok++;
                } else if (r.getCode() == ReserveCode.RESERVE_SOLD_OUT) {
                    soldOut++;
                }
            }
            assertEquals(1, ok, "exactly one buyer must win");
            assertEquals(buyers - 1, soldOut);
            assertEquals("0", connection.sync().get("bench:stock:6"));
        } finally {
            pool.shutdownNow();
        }
    }

    /** Runs the callable on the requested thread model and returns its result. */
    private <T> T on(String threadModel, Callable<T> task) throws Exception {
        if (threadModel.equals("virtual")) {
            try (ExecutorService pool = Executors.newVirtualThreadPerTaskExecutor()) {
                return pool.submit(task).get();
            }
        }
        return task.call();
    }
}
