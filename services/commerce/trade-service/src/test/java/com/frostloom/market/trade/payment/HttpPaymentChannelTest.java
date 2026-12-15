package com.frostloom.market.trade.payment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.trade.fulfillment.ExternalOutcomeUnknownException;
import com.sun.net.httpserver.HttpServer;
import java.net.InetSocketAddress;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.concurrent.atomic.AtomicReference;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;
import org.junit.jupiter.api.Test;

class HttpPaymentChannelTest {

    @Test
    void aSignedPendingPaymentReturnsTheProviderInstruction() throws Exception {
        AtomicReference<String> body = new AtomicReference<>();
        AtomicReference<String> signature = new AtomicReference<>();
        AtomicReference<String> idempotency = new AtomicReference<>();
        try (Server server = Server.start(200,
                "{\"status\":\"PENDING\",\"provider\":\"stripe\",\"providerTradeNo\":\"pi_123\","
                        + "\"payUrl\":\"https://pay.example/pi_123\"}", exchange -> {
                    body.set(new String(exchange.getRequestBody().readAllBytes(),
                            StandardCharsets.UTF_8));
                    signature.set(exchange.getRequestHeaders().getFirst("X-Payment-Signature"));
                    idempotency.set(exchange.getRequestHeaders().getFirst("Idempotency-Key"));
                })) {
            HttpPaymentChannel channel = new HttpPaymentChannel(
                    server.uri(), "payment-secret", Duration.ofSeconds(2));

            PaymentChannel.Instruction instruction = channel.create(17, 1990, "payment:17");

            assertEquals("stripe", instruction.provider());
            assertEquals("pi_123", instruction.providerTradeNo());
            assertEquals("https://pay.example/pi_123", instruction.payUrl());
            assertEquals("payment:17", idempotency.get());
            assertEquals(hmac("payment-secret", body.get()), signature.get());
            assertEquals("{\"tradeId\":17,\"amountCents\":1990,\"paymentRef\":\"payment:17\"}",
                    body.get());
        }
    }

    @Test
    void explicitProviderRefusalIsNotAnUnknownOutcome() throws Exception {
        try (Server server = Server.start(422,
                "{\"status\":\"REFUSED\",\"message\":\"currency not supported\"}",
                exchange -> {})) {
            HttpPaymentChannel channel = new HttpPaymentChannel(
                    server.uri(), "payment-secret", Duration.ofSeconds(2));

            assertThrows(PaymentChannelRefusalException.class,
                    () -> channel.create(17, 1990, "payment:17"));
        }
    }

    @Test
    void serverAndProtocolFailuresHaveUnknownOutcomes() throws Exception {
        for (Server server : new Server[] {
                Server.start(500, "{}", exchange -> {}),
                Server.start(200, "not-json", exchange -> {}),
                Server.start(200,
                        "{\"status\":\"SUCCEEDED\",\"provider\":\"stripe\",\"providerTradeNo\":\"pi_1\","
                                + "\"payUrl\":\"https://pay.example/pi_1\"}", exchange -> {}),
                Server.start(200,
                        "{\"status\":\"PENDING\",\"provider\":\"stripe\",\"providerTradeNo\":\"\","
                                + "\"payUrl\":\"https://pay.example/pi_1\"}", exchange -> {}),
                Server.start(200,
                        "{\"status\":\"PENDING\",\"provider\":\"live\",\"providerTradeNo\":\"pi_1\","
                                + "\"payUrl\":\"not-a-url\"}", exchange -> {}),
        }) {
            try (server) {
                HttpPaymentChannel channel = new HttpPaymentChannel(
                        server.uri(), "payment-secret", Duration.ofSeconds(2));
                assertThrows(ExternalOutcomeUnknownException.class,
                        () -> channel.create(17, 1990, "payment:17"));
            }
        }
    }

    private static String hmac(String secret, String body) throws Exception {
        Mac mac = Mac.getInstance("HmacSHA256");
        mac.init(new SecretKeySpec(secret.getBytes(StandardCharsets.UTF_8), "HmacSHA256"));
        StringBuilder hex = new StringBuilder();
        for (byte value : mac.doFinal(body.getBytes(StandardCharsets.UTF_8))) {
            hex.append(String.format("%02x", value));
        }
        return hex.toString();
    }

    private interface Capture {
        void accept(com.sun.net.httpserver.HttpExchange exchange) throws Exception;
    }

    private record Server(HttpServer server, int status, String response, Capture capture)
            implements AutoCloseable {
        static Server start(int status, String response, Capture capture) throws Exception {
            HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
            server.createContext("/pay", exchange -> {
                try {
                    try {
                        capture.accept(exchange);
                    } catch (Exception failure) {
                        throw new java.io.IOException(failure);
                    }
                    byte[] body = response.getBytes(StandardCharsets.UTF_8);
                    exchange.getResponseHeaders().set("Content-Type", "application/json");
                    exchange.sendResponseHeaders(status, body.length);
                    exchange.getResponseBody().write(body);
                } finally {
                    exchange.close();
                }
            });
            server.start();
            return new Server(server, status, response, capture);
        }

        URI uri() {
            return URI.create("http://127.0.0.1:" + server.getAddress().getPort() + "/pay");
        }

        @Override
        public void close() {
            server.stop(0);
        }
    }
}
