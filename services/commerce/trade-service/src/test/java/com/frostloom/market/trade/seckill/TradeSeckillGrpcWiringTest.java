package com.frostloom.market.trade.seckill;

import static org.junit.jupiter.api.Assertions.assertTrue;

import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;

/** The Spring runtime starts the Go-facing gRPC listener when configured. */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=true",
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    "spring.datasource.url=jdbc:mysql://127.0.0.1:1/commerce?connectTimeout=50",
    "spring.datasource.username=trade",
    "spring.datasource.password=trade",
    "commerce.trade.grpc-port=0",
    "commerce.trade.grpc-control-token=test-control-token"
})
class TradeSeckillGrpcWiringTest {

    @Autowired
    private TradeSeckillGrpcServer server;

    @Autowired
    private TradeSeckillGrpcService service;

    @Test
    void theConfiguredRuntimeStartsWithARealListenerAndService() {
        assertTrue(server.port() > 0);
        assertTrue(service != null);
    }
}
