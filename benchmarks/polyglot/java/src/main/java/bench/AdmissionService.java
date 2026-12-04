package bench;

import bench.v1.ReserveCode;
import bench.v1.ReserveReply;
import bench.v1.ReserveRequest;
import io.lettuce.core.ScriptOutputType;
import io.lettuce.core.api.StatefulRedisConnection;
import io.lettuce.core.api.sync.RedisCommands;
import java.util.List;

/**
 * The lua_admission scenario: run the shared reserve.lua and map its reply.
 *
 * <p>This service owns no product code. The script is the contract; this class
 * only marshals a request into it and maps the four-element reply back. Every
 * outcome is decided by the script, and this class never reinterprets a code.
 *
 * <p>Lettuce's synchronous commands are safe to call from many threads on one
 * connection — the connection serialises them — so both the platform-thread and
 * virtual-thread variants share one connection, exactly as the Go adapter
 * shares one Redis client.
 */
public final class AdmissionService {

    private final RedisCommands<String, String> redis;
    private final String script;
    private final String prefix;

    public AdmissionService(StatefulRedisConnection<String, String> connection, String script, String prefix) {
        if (connection == null) {
            throw new IllegalArgumentException("admission: connection required");
        }
        if (script == null || script.isEmpty()) {
            throw new IllegalArgumentException("admission: lua script required");
        }
        if (prefix == null || prefix.isEmpty()) {
            throw new IllegalArgumentException("admission: key prefix required");
        }
        this.redis = connection.sync();
        this.script = script;
        this.prefix = prefix;
    }

    public ReserveReply reserve(ReserveRequest req) {
        if (req.getRequestId().isEmpty()) {
            throw new IllegalArgumentException("admission: request_id required");
        }
        if (req.getActivityId() == 0 || req.getTenantId() == 0) {
            throw new IllegalArgumentException("admission: activity_id and tenant_id required");
        }
        long id = req.getActivityId();
        List<String> keys = List.of(
                prefix + "stock:" + id,
                prefix + "buyer:" + id,
                prefix + "meta:" + id,
                prefix + "req:" + id,
                prefix + "seq:" + id);
        List<String> argv = List.of(
                Long.toString(req.getTenantId()),
                req.getRequestId(),
                Long.toString(System.currentTimeMillis()));

        List<?> reply = redis.eval(script, ScriptOutputType.MULTI, keys.toArray(new String[0]), argv.toArray(new String[0]));
        if (reply == null || reply.size() != 4) {
            throw new IllegalStateException("admission: unexpected script reply " + reply);
        }
        long code = toLong(reply.get(0), "code");
        long remain = toLong(reply.get(1), "remain");
        String voucher = reply.get(2) instanceof String s ? s : "";
        long replayed = toLong(reply.get(3), "replay flag");

        return ReserveReply.newBuilder()
                .setCode(ReserveCode.forNumber((int) code))
                .setRemain((int) remain)
                .setVoucher(voucher)
                .setReplayed(replayed == 1)
                .build();
    }

    private static long toLong(Object v, String field) {
        if (v instanceof Long l) {
            return l;
        }
        if (v instanceof byte[] b) {
            return Long.parseLong(new String(b));
        }
        if (v instanceof String s) {
            return Long.parseLong(s);
        }
        throw new IllegalStateException("admission: unexpected " + field + " " + v);
    }
}
