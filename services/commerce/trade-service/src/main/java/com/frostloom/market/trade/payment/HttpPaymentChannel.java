package com.frostloom.market.trade.payment;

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

/** Provider-neutral HMAC-signed HTTP payment adapter. */
public final class HttpPaymentChannel implements PaymentChannel {

    private static final int MAX_RESPONSE_BYTES = 4096;
    private final URI endpoint;
    private final byte[] secret;
    private final Duration timeout;
    private final HttpClient client;
    private final ObjectMapper json = new ObjectMapper();

    public HttpPaymentChannel(URI endpoint, String secret, Duration timeout) {
        if (endpoint == null || endpoint.getHost() == null
                || !("http".equals(endpoint.getScheme()) || "https".equals(endpoint.getScheme()))) {
            throw new IllegalArgumentException("payment endpoint must be an absolute http(s) URI");
        }
        if (secret == null || secret.isBlank()) {
            throw new IllegalArgumentException("payment HTTP secret is required");
        }
        if (timeout == null || timeout.isZero() || timeout.isNegative()
                || timeout.compareTo(Duration.ofSeconds(30)) > 0) {
            throw new IllegalArgumentException("payment timeout must be between 1ms and 30s");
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
    public Instruction create(long tradeId, long amountCents, String paymentRef) {
        if (tradeId <= 0 || amountCents <= 0 || paymentRef == null || paymentRef.isBlank()) {
            throw new IllegalArgumentException("payment trade, amount and reference must be positive");
        }
        byte[] body;
        try {
            ObjectNode payload = json.createObjectNode()
                    .put("tradeId", tradeId)
                    .put("amountCents", amountCents)
                    .put("paymentRef", paymentRef);
            body = json.writeValueAsBytes(payload);
        } catch (Exception impossible) {
            throw new IllegalStateException("could not encode payment request", impossible);
        }
        HttpRequest request = HttpRequest.newBuilder(endpoint)
                .timeout(timeout)
                .header("Content-Type", "application/json")
                .header("Accept", "application/json")
                .header("Idempotency-Key", paymentRef)
                .header("X-Payment-Signature", sign(body))
                .POST(HttpRequest.BodyPublishers.ofByteArray(body))
                .build();
        HttpResponse<byte[]> response;
        try {
            response = client.send(request, HttpResponse.BodyHandlers.ofByteArray());
        } catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
            throw new ExternalOutcomeUnknownException("payment provider call was interrupted");
        } catch (Exception unavailable) {
            throw new ExternalOutcomeUnknownException("payment provider outcome is unknown");
        }
        int status = response.statusCode();
        if (status >= 400 && status < 500) {
            throw new PaymentChannelRefusalException(
                    "payment provider refused " + paymentRef);
        }
        if (status < 200 || status >= 300 || response.body() == null
                || response.body().length > MAX_RESPONSE_BYTES) {
            throw new ExternalOutcomeUnknownException("payment provider returned an unknown outcome");
        }
        try {
            JsonNode reply = json.readTree(response.body());
            String provider = reply.path("provider").asText();
            String providerTradeNo = reply.path("providerTradeNo").asText();
            String payUrl = reply.path("payUrl").asText();
            if (!"PENDING".equals(reply.path("status").asText())
                    || provider.isBlank() || providerTradeNo.isBlank() || payUrl.isBlank()
                    || !absoluteHttpUrl(payUrl)) {
                throw new ExternalOutcomeUnknownException(
                        "payment provider response is not a valid pending payment");
            }
            return new Instruction(provider, providerTradeNo, payUrl);
        } catch (ExternalOutcomeUnknownException invalid) {
            throw invalid;
        } catch (Exception malformed) {
            throw new ExternalOutcomeUnknownException("payment provider response is malformed");
        }
    }

    private static boolean absoluteHttpUrl(String value) {
        try {
            URI candidate = URI.create(value);
            return candidate.getHost() != null
                    && ("http".equals(candidate.getScheme())
                            || "https".equals(candidate.getScheme()));
        } catch (IllegalArgumentException malformed) {
            return false;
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
