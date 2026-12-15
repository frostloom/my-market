package com.frostloom.market.trade.fulfillment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.sun.net.httpserver.HttpServer;
import java.net.InetSocketAddress;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.concurrent.atomic.AtomicReference;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;
import org.junit.jupiter.api.Test;

class HttpPhysicalShipPortTest {

    @Test
    void aSignedAcceptanceReturnsTheTrackingReference() throws Exception {
        AtomicReference<String> body = new AtomicReference<>();
        AtomicReference<String> signature = new AtomicReference<>();
        AtomicReference<String> idempotency = new AtomicReference<>();
        FulfillmentRef reference = new FulfillmentRef("PHYSICAL", 17, 23);
        try (Server server = Server.start(200,
                "{\"status\":\"ACCEPTED\",\"trackingRef\":\"YT-001\"}", exchange -> {
                    body.set(new String(exchange.getRequestBody().readAllBytes(),
                            StandardCharsets.UTF_8));
                    signature.set(exchange.getRequestHeaders().getFirst("X-Shipment-Signature"));
                    idempotency.set(exchange.getRequestHeaders().getFirst("Idempotency-Key"));
                })) {
            HttpPhysicalShipPort port = new HttpPhysicalShipPort(
                    server.uri(), "shipping-secret", Duration.ofSeconds(2));

            assertEquals("YT-001", port.ship(17, 23, 2, reference));

            assertEquals(reference.encode(), idempotency.get());
            assertEquals(hmac("shipping-secret", body.get()), signature.get());
            assertEquals("{\"orderId\":17,\"lineId\":23,\"quantity\":2,\"shipmentRef\":\""
                            + reference.encode() + "\"}", body.get());
        }
    }

    @Test
    void explicitCarrierRefusalDidNotHandOverTheParcel() throws Exception {
        try (Server server = Server.start(409,
                "{\"status\":\"REFUSED\",\"message\":\"address is not serviceable\"}",
                exchange -> {})) {
            HttpPhysicalShipPort port = new HttpPhysicalShipPort(
                    server.uri(), "shipping-secret", Duration.ofSeconds(2));

            assertThrows(ShipmentRefusedException.class,
                    () -> port.ship(17, 23, 2, new FulfillmentRef("PHYSICAL", 17, 23)));
        }
    }

    @Test
    void serverAndProtocolFailuresHaveUnknownOutcomes() throws Exception {
        for (Server server : new Server[] {
                Server.start(500, "{}", exchange -> {}),
                Server.start(200, "not-json", exchange -> {}),
                Server.start(200,
                        "{\"status\":\"ACCEPTED\",\"trackingRef\":\"\"}", exchange -> {}),
                Server.start(200,
                        "{\"status\":\"PENDING\",\"trackingRef\":\"YT-001\"}", exchange -> {}),
        }) {
            try (server) {
                HttpPhysicalShipPort port = new HttpPhysicalShipPort(
                        server.uri(), "shipping-secret", Duration.ofSeconds(2));
                assertThrows(ExternalOutcomeUnknownException.class,
                        () -> port.ship(17, 23, 2,
                                new FulfillmentRef("PHYSICAL", 17, 23)));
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
            server.createContext("/ship", exchange -> {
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
            return URI.create("http://127.0.0.1:" + server.getAddress().getPort() + "/ship");
        }

        @Override
        public void close() {
            server.stop(0);
        }
    }
}
