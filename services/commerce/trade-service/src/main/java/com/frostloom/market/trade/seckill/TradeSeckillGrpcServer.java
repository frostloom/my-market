package com.frostloom.market.trade.seckill;

import io.grpc.Server;
import io.grpc.ServerInterceptors;
import io.grpc.netty.shaded.io.grpc.netty.NettyServerBuilder;
import java.io.IOException;
import java.util.concurrent.TimeUnit;

/** A small lifecycle owner for Trade's Go-facing gRPC endpoint. */
public final class TradeSeckillGrpcServer implements AutoCloseable {

    private final Server server;

    private TradeSeckillGrpcServer(Server server) {
        this.server = server;
    }

    public static TradeSeckillGrpcServer start(int port, TradeSeckillGrpcService service,
            String token) {
        if (port < 0 || port > 65535) {
            throw new IllegalArgumentException("gRPC port must be 0..65535");
        }
        Server server = NettyServerBuilder.forPort(port)
                .addService(ServerInterceptors.intercept(service,
                        new SeckillControlTokenInterceptor(token)))
                .build();
        try {
            return new TradeSeckillGrpcServer(server.start());
        } catch (IOException failed) {
            throw new IllegalStateException("start trade seckill gRPC", failed);
        }
    }

    public int port() {
        return server.getPort();
    }

    @Override
    public void close() {
        server.shutdownNow();
        try {
            server.awaitTermination(5, TimeUnit.SECONDS);
        } catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
        }
    }
}
