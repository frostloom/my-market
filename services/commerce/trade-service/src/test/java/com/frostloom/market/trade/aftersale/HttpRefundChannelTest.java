package com.frostloom.market.trade.aftersale;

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

class HttpRefundChannelTest {

    @Test
    void aSignedSuccessReturnsTheProviderAmount() throws Exception {
        AtomicReference<String> body = new AtomicReference<>();
        AtomicReference<String> signature = new AtomicReference<>();
        AtomicReference<String> idempotency = new AtomicReference<>();
        try (Server server = Server.start(200,
                "{\"status\":\"SUCCEEDED\",\"refundedCents\":100}", exchange -> {
                    body.set(new String(exchange.getRequestBody().readAllBytes(),
                            StandardCharsets.UTF_8));
                    signature.set(exchange.getRequestHeaders().getFirst("X-Refund-Signature"));
                    idempotency.set(exchange.getRequestHeaders().getFirst("Idempotency-Key"));
                })) {
            HttpRefundChannel channel = new HttpRefundChannel(
                    server.uri(), "refund-secret", Duration.ofSeconds(2));

            assertEquals(100, channel.refund(7, 100, "refund-7"));

            assertEquals("refund-7", idempotency.get());
            assertEquals(hmac("refund-secret", body.get()), signature.get());
            assertEquals("{\"requestId\":7,\"amountCents\":100,\"refundRef\":\"refund-7\"}",
                    body.get());
        }
    }

    @Test
    void explicitProviderRefusalIsNotAnUnknownOutcome() throws Exception {
        try (Server server = Server.start(409,
                "{\"status\":\"REFUSED\",\"message\":\"not refundable\"}", exchange -> {
                })) {
            HttpRefundChannel channel = new HttpRefundChannel(
                    server.uri(), "refund-secret", Duration.ofSeconds(2));

            assertThrows(ChannelRefusalException.class,
                    () -> channel.refund(7, 100, "refund-7"));
        }
    }

    @Test
    void transportAndProtocolFailuresAreUnknownOutcomes() throws Exception {
        for (Server server : new Server[] {
                Server.start(500, "{}", exchange -> {}),
                Server.start(200, "not-json", exchange -> {}),
        }) {
            try (server) {
                HttpRefundChannel channel = new HttpRefundChannel(
                        server.uri(), "refund-secret", Duration.ofSeconds(2));
                assertThrows(ExternalOutcomeUnknownException.class,
                        () -> channel.refund(7, 100, "refund-7"));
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
            server.createContext("/refund", exchange -> {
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
            return URI.create("http://127.0.0.1:" + server.getAddress().getPort() + "/refund");
        }

        @Override
        public void close() {
            server.stop(0);
        }
    }
}
