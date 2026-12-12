package com.frostloom.market.trade.seckill;

import io.grpc.Context;
import io.grpc.Contexts;
import io.grpc.Metadata;
import io.grpc.ServerCall;
import io.grpc.ServerCallHandler;
import io.grpc.ServerInterceptor;
import io.grpc.Status;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;

/**
 * The Go authority RPCs require exactly one control-plane token.
 *
 * <p>Duplicate headers are refused rather than selecting one: accepting a
 * duplicate would make two callers with different claims look identical.
 */
public final class SeckillControlTokenInterceptor implements ServerInterceptor {

    public static final Metadata.Key<String> TOKEN =
            Metadata.Key.of("x-control-token", Metadata.ASCII_STRING_MARSHALLER);

    private final byte[] expected;

    public SeckillControlTokenInterceptor(String token) {
        if (token == null || token.isBlank()) {
            throw new IllegalArgumentException("seckill gRPC requires a control token");
        }
        this.expected = token.getBytes(StandardCharsets.UTF_8);
    }

    @Override
    public <ReqT, RespT> ServerCall.Listener<ReqT> interceptCall(
            ServerCall<ReqT, RespT> call, Metadata headers,
            ServerCallHandler<ReqT, RespT> next) {
        Iterable<String> values = headers.getAll(TOKEN);
        String token = values == null ? null : values.iterator().hasNext()
                ? values.iterator().next() : null;
        boolean exactlyOne = values != null && count(values) == 1;
        if (!exactlyOne || !MessageDigest.isEqual(expected,
                token.getBytes(StandardCharsets.UTF_8))) {
            call.close(Status.UNAUTHENTICATED.withDescription("control token required"),
                    new Metadata());
            return new ServerCall.Listener<>() {
            };
        }
        return Contexts.interceptCall(Context.current(), call, headers, next);
    }

    private static int count(Iterable<String> values) {
        int count = 0;
        for (String ignored : values) {
            count++;
        }
        return count;
    }
}
