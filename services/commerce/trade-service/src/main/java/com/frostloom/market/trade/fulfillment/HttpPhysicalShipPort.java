package com.frostloom.market.trade.fulfillment;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;

/** Provider-neutral HMAC-signed HTTP carrier adapter. */
public final class HttpPhysicalShipPort implements PhysicalShipPort {

    private static final int MAX_RESPONSE_BYTES = 4096;
    private final URI endpoint;
    private final byte[] secret;
    private final Duration timeout;
    private final HttpClient client;
    private final ObjectMapper json = new ObjectMapper();

    public HttpPhysicalShipPort(URI endpoint, String secret, Duration timeout) {
        if (endpoint == null || endpoint.getHost() == null
                || !("http".equals(endpoint.getScheme()) || "https".equals(endpoint.getScheme()))) {
            throw new IllegalArgumentException("shipping endpoint must be an absolute http(s) URI");
        }
        if (secret == null || secret.isBlank()) {
            throw new IllegalArgumentException("shipping HTTP secret is required");
        }
        if (timeout == null || timeout.isZero() || timeout.isNegative()
                || timeout.compareTo(Duration.ofSeconds(30)) > 0) {
            throw new IllegalArgumentException("shipping timeout must be between 1ms and 30s");
        }
        this.endpoint = endpoint;
        this.secret = secret.getBytes(StandardCharsets.UTF_8);
        this.timeout = timeout;
        this.client = HttpClient.newBuilder()
                .connectTimeout(timeout.compareTo(Duration.ofSeconds(2)) < 0
                        ? timeout : Duration.ofSeconds(2))
                .followRedirects(HttpClient.Redirect.NEVER)
                .build();
    }

    @Override
    public String ship(long orderId, long lineId, long quantity, FulfillmentRef reference) {
        if (orderId <= 0 || lineId <= 0 || quantity <= 0 || reference == null
                || reference.encode().isBlank()) {
            throw new IllegalArgumentException("shipment order, line, quantity and reference must be positive");
        }
        byte[] body;
        try {
            ObjectNode payload = json.createObjectNode()
                    .put("orderId", orderId)
                    .put("lineId", lineId)
                    .put("quantity", quantity)
                    .put("shipmentRef", reference.encode());
            body = json.writeValueAsBytes(payload);
        } catch (Exception impossible) {
            throw new IllegalStateException("could not encode shipment request", impossible);
        }
        HttpRequest request = HttpRequest.newBuilder(endpoint)
                .timeout(timeout)
                .header("Content-Type", "application/json")
                .header("Accept", "application/json")
                .header("Idempotency-Key", reference.encode())
                .header("X-Shipment-Signature", sign(body))
                .POST(HttpRequest.BodyPublishers.ofByteArray(body))
                .build();
        HttpResponse<byte[]> response;
        try {
            response = client.send(request, HttpResponse.BodyHandlers.ofByteArray());
        } catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
            throw new ExternalOutcomeUnknownException("carrier call was interrupted");
        } catch (Exception unavailable) {
            throw new ExternalOutcomeUnknownException("carrier outcome is unknown");
        }
        int status = response.statusCode();
        if (status >= 400 && status < 500) {
            throw new ShipmentRefusedException(
                    "carrier refused shipment " + reference.encode());
        }
        if (status < 200 || status >= 300 || response.body() == null
                || response.body().length > MAX_RESPONSE_BYTES) {
            throw new ExternalOutcomeUnknownException("carrier returned an unknown outcome");
        }
        try {
            JsonNode reply = json.readTree(response.body());
            String trackingRef = reply.path("trackingRef").asText();
            if (!"ACCEPTED".equals(reply.path("status").asText())
                    || trackingRef.isBlank()) {
                throw new ExternalOutcomeUnknownException("carrier response is not a valid acceptance");
            }
            return trackingRef;
        } catch (ExternalOutcomeUnknownException invalid) {
            throw invalid;
        } catch (Exception malformed) {
            throw new ExternalOutcomeUnknownException("carrier response is malformed");
        }
    }

    private String sign(byte[] body) {
        try {
            Mac mac = Mac.getInstance("HmacSHA256");
            mac.init(new SecretKeySpec(secret, "HmacSHA256"));
            StringBuilder hex = new StringBuilder();
            for (byte value : mac.doFinal(body)) {
                hex.append(String.format("%02x", value));
            }
            return hex.toString();
        } catch (Exception impossible) {
            throw new IllegalStateException("HmacSHA256 is required by the JDK", impossible);
        }
    }
}
