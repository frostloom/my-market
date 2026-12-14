package com.frostloom.market.trade.aftersale;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;
import com.frostloom.market.trade.fulfillment.ExternalOutcomeUnknownException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;

/** Provider-neutral HMAC-signed HTTP refund adapter. */
public final class HttpRefundChannel implements RefundChannel {

    private static final int MAX_RESPONSE_BYTES = 4096;
    private final URI endpoint;
    private final byte[] secret;
    private final Duration timeout;
    private final HttpClient client;
    private final ObjectMapper json = new ObjectMapper();

    public HttpRefundChannel(URI endpoint, String secret, Duration timeout) {
        if (endpoint == null || endpoint.getHost() == null
                || !("http".equals(endpoint.getScheme()) || "https".equals(endpoint.getScheme()))) {
            throw new IllegalArgumentException("refund endpoint must be an absolute http(s) URI");
        }
        if (secret == null || secret.isBlank()) {
            throw new IllegalArgumentException("refund HTTP secret is required");
        }
        if (timeout == null || timeout.isZero() || timeout.isNegative()
                || timeout.compareTo(Duration.ofSeconds(30)) > 0) {
            throw new IllegalArgumentException("refund timeout must be between 1ms and 30s");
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
    public long refund(long requestId, long amountCents, String refundRef) {
        if (requestId <= 0 || amountCents <= 0 || refundRef == null || refundRef.isBlank()) {
            throw new IllegalArgumentException("refund request, amount and reference must be positive");
        }
        byte[] body;
        try {
            ObjectNode payload = json.createObjectNode()
                    .put("requestId", requestId)
                    .put("amountCents", amountCents)
                    .put("refundRef", refundRef);
            body = json.writeValueAsBytes(payload);
        } catch (Exception impossible) {
            throw new IllegalStateException("could not encode refund request", impossible);
        }
        HttpRequest request = HttpRequest.newBuilder(endpoint)
                .timeout(timeout)
                .header("Content-Type", "application/json")
                .header("Accept", "application/json")
                .header("Idempotency-Key", refundRef)
                .header("X-Refund-Signature", sign(body))
                .POST(HttpRequest.BodyPublishers.ofByteArray(body))
                .build();
        HttpResponse<byte[]> response;
        try {
            response = client.send(request, HttpResponse.BodyHandlers.ofByteArray());
        } catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
            throw new ExternalOutcomeUnknownException("refund provider call was interrupted");
        } catch (Exception unavailable) {
            throw new ExternalOutcomeUnknownException("refund provider outcome is unknown");
        }
        int status = response.statusCode();
        if (status >= 400 && status < 500) {
            throw new ChannelRefusalException("refund provider refused " + refundRef);
        }
        if (status < 200 || status >= 300 || response.body() == null
                || response.body().length > MAX_RESPONSE_BYTES) {
            throw new ExternalOutcomeUnknownException("refund provider returned an unknown outcome");
        }
        try {
            JsonNode reply = json.readTree(response.body());
            long refunded = reply.path("refundedCents").asLong(0);
            if (!"SUCCEEDED".equals(reply.path("status").asText())
                    || refunded <= 0 || refunded > amountCents) {
                throw new ExternalOutcomeUnknownException("refund provider response is not a valid success");
            }
            return refunded;
        } catch (ExternalOutcomeUnknownException invalid) {
            throw invalid;
        } catch (Exception malformed) {
            throw new ExternalOutcomeUnknownException("refund provider response is malformed");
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
