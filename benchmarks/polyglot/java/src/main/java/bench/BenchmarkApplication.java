package bench;

import bench.v1.AdmissionServiceGrpc;
import bench.v1.Chunk;
import bench.v1.GetOrderRequest;
import bench.v1.OrderQueryServiceGrpc;
import bench.v1.OrderReply;
import bench.v1.ReserveReply;
import bench.v1.ReserveRequest;
import bench.v1.StreamRequest;
import bench.v1.StreamServiceGrpc;
import io.grpc.Server;
import io.grpc.ServerBuilder;
import io.grpc.Status;
import io.grpc.protobuf.services.HealthStatusManager;
import io.grpc.stub.StreamObserver;
import io.lettuce.core.ClientOptions;
import io.lettuce.core.support.ConnectionPoolSupport;
import io.lettuce.core.RedisClient;
import io.lettuce.core.RedisURI;
import io.lettuce.core.api.StatefulRedisConnection;
import org.apache.commons.pool2.impl.GenericObjectPool;
import org.apache.commons.pool2.impl.GenericObjectPoolConfig;
import com.zaxxer.hikari.HikariConfig;
import com.zaxxer.hikari.HikariDataSource;
import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Duration;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * Exposes the four benchmark scenarios over gRPC so both runtimes can be driven
 * by the same load generator. It reads the same environment the compose file
 * gives go-bench, which is what makes the two comparable: same addresses, same
 * pool sizes, same timeouts, same shared Lua file.
 */
public final class BenchmarkApplication {

    private static final Logger log = LoggerFactory.getLogger(BenchmarkApplication.class);

    public static void main(String[] args) throws Exception {
        String listenAddr = envOr("LISTEN_ADDR", ":9090");
        int port = Integer.parseInt(listenAddr.substring(listenAddr.lastIndexOf(':') + 1));

        Duration connectTimeout = Duration.ofMillis(mustInt("CONNECT_TIMEOUT_MS"));
        Duration requestTimeout = Duration.ofMillis(mustInt("REQUEST_TIMEOUT_MS"));
        int redisPool = mustInt("REDIS_POOL");

        RedisURI uri = RedisURI.create("redis://" + mustEnv("REDIS_ADDR"));
        uri.setTimeout(requestTimeout);
        RedisClient redisClient = RedisClient.create(uri);
        redisClient.setOptions(ClientOptions.builder()
                .autoReconnect(true)
                .disconnectedBehavior(ClientOptions.DisconnectedBehavior.REJECT_COMMANDS)
                .build());
        // REDIS_POOL is the same bound the Go client gets from PoolSize. Lettuce
        // has no client-side pool of its own, so the pool is built explicitly;
        // without it every Lua call would serialize on one connection.
        GenericObjectPool<StatefulRedisConnection<String, String>> redisPooled =
                ConnectionPoolSupport.createGenericObjectPool(redisClient::connect,
                        new GenericObjectPoolConfig<>() {{
                            setMaxTotal(redisPool);
                            setMaxIdle(redisPool);
                            setMinIdle(redisPool);
                        }});
        String luaPath = mustEnv("LUA_PATH");
        String lua = Files.readString(Path.of(luaPath));
        AdmissionService admission = new AdmissionService(() -> {
            try {
                return redisPooled.borrowObject();
            } catch (Exception e) {
                throw new IllegalStateException("redis: borrow connection", e);
            }
        }, lua, envOr("BENCH_REDIS_PREFIX", "bench:"));
        log.info("redis connected to {} with a pool of {}", mustEnv("REDIS_ADDR"), redisPool);

        // MYSQL_ADDR is host:port; the benchmark schema is separate so the service
        // can assert its prefix. Build the DSN here so both runtimes share one shape.
        String schema = envOr("BENCH_SCHEMA_PREFIX", "bench_") + "orders";
        String dsn = "jdbc:mysql://" + mustEnv("MYSQL_ADDR") + "/" + schema
                + "?user=" + mustEnv("MYSQL_USER")
                + "&password=" + mustEnv("MYSQL_PASSWORD")
                + "&connectTimeout=" + connectTimeout.toMillis()
                + "&socketTimeout=" + requestTimeout.toMillis();
        // A pool sized to MYSQL_MAX_OPEN, not one shared connection: the Go side
        // gets that many, and comparing a serialized Java against a pooled Go
        // would measure the pool, not the runtime.
        HikariConfig poolConfig = new HikariConfig();
        poolConfig.setJdbcUrl(dsn);
        poolConfig.setMaximumPoolSize(mustInt("MYSQL_MAX_OPEN"));
        poolConfig.setMinimumIdle(mustInt("MYSQL_MAX_IDLE"));
        poolConfig.setConnectionTimeout(connectTimeout.toMillis());
        HikariDataSource mysql = new HikariDataSource(poolConfig);
        OrderQueryService orderQuery = new OrderQueryService(mysql, schema);

        StreamService stream = new StreamService();
        HealthStatusManager health = new HealthStatusManager();

        // THREAD_MODEL picks the gRPC call executor: "virtual" runs every RPC on
        // a virtual thread, "platform" on a fixed pool. Both are explicit, so a
        // "java-virtual" run is really virtual and a "java-platform" run is not
        // accidentally the JDK's shared pool.
        String threadModel = envOr("THREAD_MODEL", "virtual");
        java.util.concurrent.ExecutorService rpcExecutor = threadModel.equals("virtual")
                ? java.util.concurrent.Executors.newVirtualThreadPerTaskExecutor()
                : java.util.concurrent.Executors.newFixedThreadPool(
                        Integer.parseInt(envOr("RPC_THREADS", "64")));
        log.info("rpc thread model: {}", threadModel);

        Server server = ServerBuilder.forPort(port)
                .executor(rpcExecutor)
                .addService(new AdmissionRpc(admission))
                .addService(new OrderQueryRpc(orderQuery))
                .addService(new StreamRpc(stream))
                .addService(health.getHealthService())
                .build()
                .start();
        health.setStatus("", io.grpc.health.v1.HealthCheckResponse.ServingStatus.SERVING);
        log.info("java-bench listening on :{}", port);

        Runtime.getRuntime().addShutdownHook(new Thread(() -> {
            // Order matters for a clean exit: the gRPC server first so no RPC
            // is mid-flight, then the executors, then the clients. An exception
            // in a shutdown hook aborts the remaining hooks, including JFR's
            // exit dump, so each step is isolated.
            try {
                server.shutdown();
            } catch (RuntimeException ignored) {
            }
            try {
                rpcExecutor.shutdownNow();
            } catch (RuntimeException ignored) {
            }
            try {
                mysql.close();
            } catch (RuntimeException ignored) {
            }
            try {
                redisPooled.close();
            } catch (Exception ignored) {
            }
            try {
                redisClient.shutdown();
            } catch (RuntimeException ignored) {
            }
        }));
        server.awaitTermination();
    }

    private static final class AdmissionRpc extends AdmissionServiceGrpc.AdmissionServiceImplBase {
        private final AdmissionService svc;

        AdmissionRpc(AdmissionService svc) {
            this.svc = svc;
        }

        @Override
        public void reserve(ReserveRequest req, StreamObserver<ReserveReply> out) {
            try {
                out.onNext(svc.reserve(req));
                out.onCompleted();
            } catch (Exception e) {
                out.onError(Status.INTERNAL.withDescription(e.getMessage()).asRuntimeException());
            }
        }
    }

    private static final class OrderQueryRpc extends OrderQueryServiceGrpc.OrderQueryServiceImplBase {
        private final OrderQueryService svc;

        OrderQueryRpc(OrderQueryService svc) {
            this.svc = svc;
        }

        @Override
        public void getOrder(GetOrderRequest req, StreamObserver<OrderReply> out) {
            try {
                out.onNext(svc.getOrder(req));
                out.onCompleted();
            } catch (Exception e) {
                out.onError(Status.NOT_FOUND.withDescription(e.getMessage()).asRuntimeException());
            }
        }
    }

    private static final class StreamRpc extends StreamServiceGrpc.StreamServiceImplBase {
        private final StreamService svc;

        StreamRpc(StreamService svc) {
            this.svc = svc;
        }

        @Override
        public void stream(StreamRequest req, StreamObserver<Chunk> out) {
            try {
                svc.stream(req, chunk -> {
                    out.onNext(chunk);
                    // A cancelled client throws from onNext on the next frame; the
                    // loop below also checks the interrupt flag.
                    return !Thread.currentThread().isInterrupted();
                });
                out.onCompleted();
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
                out.onError(Status.CANCELLED.withDescription("client cancelled").asRuntimeException());
            } catch (Exception e) {
                out.onError(Status.INTERNAL.withDescription(e.getMessage()).asRuntimeException());
            }
        }
    }

    private static String envOr(String key, String fallback) {
        String v = System.getenv(key);
        return v == null || v.isEmpty() ? fallback : v;
    }

    private static String mustEnv(String key) {
        String v = System.getenv(key);
        if (v == null || v.isEmpty()) {
            throw new IllegalStateException(key + " is required");
        }
        return v;
    }

    private static int mustInt(String key) {
        String raw = mustEnv(key);
        try {
            return Integer.parseInt(raw);
        } catch (NumberFormatException e) {
            throw new IllegalStateException(key + "=" + raw + " is not an integer", e);
        }
    }
}
