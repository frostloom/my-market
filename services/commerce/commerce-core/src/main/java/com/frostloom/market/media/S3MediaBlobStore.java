package com.frostloom.market.media;

import java.io.IOException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.time.Clock;
import java.time.Duration;
import java.time.ZoneOffset;
import java.time.format.DateTimeFormatter;
import java.util.HexFormat;
import java.util.NoSuchElementException;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;

/**
 * S3-compatible object storage adapter using path-style requests and AWS
 * Signature Version 4. It works with MinIO and S3 endpoints while preserving
 * the existing opaque {@code /api/media/<id>} URL contract.
 */
public final class S3MediaBlobStore implements MediaBlobStore {

    private static final DateTimeFormatter AMZ_DATE =
            DateTimeFormatter.ofPattern("yyyyMMdd'T'HHmmss'Z'").withZone(ZoneOffset.UTC);

    private final URI endpoint;
    private final String bucket;
    private final String region;
    private final String accessKey;
    private final String secretKey;
    private final String keyPrefix;
    private final Duration timeout;
    private final Clock clock;
    private final HttpClient http;

    public S3MediaBlobStore(String endpoint, String bucket, String region,
            String accessKey, String secretKey, String prefix, Duration timeout) {
        this(endpoint, bucket, region, accessKey, secretKey, prefix, timeout, Clock.systemUTC());
    }

    S3MediaBlobStore(String endpoint, String bucket, String region,
            String accessKey, String secretKey, String prefix, Duration timeout, Clock clock) {
        this.endpoint = endpointUri(endpoint);
        this.bucket = required(bucket, "S3 media bucket");
        this.region = required(region, "S3 media region");
        this.accessKey = required(accessKey, "S3 media access key");
        this.secretKey = required(secretKey, "S3 media secret key");
        this.keyPrefix = trimSlashes(prefix);
        if (timeout == null || timeout.isZero() || timeout.isNegative()) {
            throw new IllegalArgumentException("S3 media timeout must be positive");
        }
        this.timeout = timeout;
        this.clock = clock;
        this.http = HttpClient.newBuilder().connectTimeout(timeout).build();
    }

    @Override
    public void put(String id, byte[] bytes) {
        URI uri = objectUri(id);
        HttpRequest request = signed("PUT", uri, bytes);
        HttpResponse<byte[]> response = send(request);
        if (response.statusCode() < 200 || response.statusCode() >= 300) {
            throw new IllegalStateException("S3 media PUT failed with status " + response.statusCode());
        }
    }

    @Override
    public byte[] get(String id) {
        URI uri = objectUri(id);
        HttpRequest request = signed("GET", uri, new byte[0]);
        HttpResponse<byte[]> response = send(request);
        if (response.statusCode() == 404) {
            throw new NoSuchElementException("media bytes not found for " + id);
        }
        if (response.statusCode() < 200 || response.statusCode() >= 300) {
            throw new IllegalStateException("S3 media GET failed with status " + response.statusCode());
        }
        return response.body();
    }

    @Override
    public void delete(String id) {
        URI uri = objectUri(id);
        HttpRequest request = signed("DELETE", uri, new byte[0]);
        HttpResponse<byte[]> response = send(request);
        int status = response.statusCode();
        if (status != 404 && (status < 200 || status >= 300)) {
            throw new IllegalStateException("S3 media DELETE failed with status " + status);
        }
    }

    private URI objectUri(String id) {
        String key = keyPrefix.isEmpty() ? encodeSegment(id) : keyPrefix + "/" + encodeSegment(id);
        String base = endpoint.toString();
        if (base.endsWith("/")) {
            base = base.substring(0, base.length() - 1);
        }
        return URI.create(base + "/" + encodeSegment(bucket) + "/" + key);
    }

    private HttpRequest signed(String method, URI uri, byte[] payload) {
        String amzDate = AMZ_DATE.format(clock.instant());
        String dateStamp = amzDate.substring(0, 8);
        String payloadHash = hex(sha256(payload == null ? new byte[0] : payload));
        String host = uri.getHost() + (uri.getPort() == -1 ? "" : ":" + uri.getPort());
        String canonicalHeaders = "host:" + host + "\n"
                + "x-amz-content-sha256:" + payloadHash + "\n"
                + "x-amz-date:" + amzDate + "\n";
        String signedHeaders = "host;x-amz-content-sha256;x-amz-date";
        String canonicalRequest = method + "\n"
                + uri.getRawPath() + "\n"
                + "\n"
                + canonicalHeaders + "\n"
                + signedHeaders + "\n"
                + payloadHash;
        String scope = dateStamp + "/" + region + "/s3/aws4_request";
        String stringToSign = "AWS4-HMAC-SHA256\n"
                + amzDate + "\n"
                + scope + "\n"
                + hex(sha256(canonicalRequest.getBytes(StandardCharsets.UTF_8)));
        byte[] signingKey = hmac(("AWS4" + secretKey).getBytes(StandardCharsets.UTF_8), dateStamp);
        signingKey = hmac(signingKey, region);
        signingKey = hmac(signingKey, "s3");
        signingKey = hmac(signingKey, "aws4_request");
        String signature = hex(hmac(signingKey, stringToSign));
        String authorization = "AWS4-HMAC-SHA256 Credential=" + accessKey + "/" + scope
                + ", SignedHeaders=" + signedHeaders + ", Signature=" + signature;
        HttpRequest.BodyPublisher body = payload == null
                ? HttpRequest.BodyPublishers.noBody()
                : HttpRequest.BodyPublishers.ofByteArray(payload);
        return HttpRequest.newBuilder(uri)
                .timeout(timeout)
                .header("x-amz-content-sha256", payloadHash)
                .header("x-amz-date", amzDate)
                .header("Authorization", authorization)
                .method(method, body)
                .build();
    }

    private HttpResponse<byte[]> send(HttpRequest request) {
        try {
            return http.send(request, HttpResponse.BodyHandlers.ofByteArray());
        } catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
            throw new IllegalStateException("S3 media request interrupted", interrupted);
        } catch (IOException failure) {
            throw new IllegalStateException("S3 media request failed", failure);
        }
    }

    private static URI endpointUri(String raw) {
        String value = required(raw, "S3 media endpoint");
        if (!value.startsWith("http://") && !value.startsWith("https://")) {
            throw new IllegalArgumentException("S3 media endpoint must use http or https");
        }
        URI uri = URI.create(value);
        if (uri.getHost() == null || uri.getHost().isBlank()) {
            throw new IllegalArgumentException("S3 media endpoint must name a host");
        }
        if (uri.getQuery() != null || uri.getFragment() != null) {
            throw new IllegalArgumentException("S3 media endpoint must not contain query or fragment");
        }
        return uri;
    }

    private static String required(String value, String label) {
        if (value == null || value.isBlank()) {
            throw new IllegalArgumentException(label + " must be configured");
        }
        return value.trim();
    }

    private static String trimSlashes(String raw) {
        if (raw == null) {
            return "";
        }
        return raw.trim().replaceAll("^/+|/+$", "");
    }

    private static String encodeSegment(String value) {
        if (value == null || value.isBlank()) {
            throw new IllegalArgumentException("media id must not be blank");
        }
        StringBuilder out = new StringBuilder();
        for (byte b : value.getBytes(StandardCharsets.UTF_8)) {
            char c = (char) (b & 0xff);
            if ((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
                    || c == '-' || c == '_' || c == '.' || c == '~') {
                out.append(c);
            } else {
                out.append('%').append(String.format("%02X", b & 0xff));
            }
        }
        return out.toString();
    }

    private static byte[] sha256(byte[] bytes) {
        try {
            return MessageDigest.getInstance("SHA-256").digest(bytes);
        } catch (NoSuchAlgorithmException impossible) {
            throw new IllegalStateException(impossible);
        }
    }

    private static byte[] hmac(byte[] key, String value) {
        try {
            Mac mac = Mac.getInstance("HmacSHA256");
            mac.init(new SecretKeySpec(key, "HmacSHA256"));
            return mac.doFinal(value.getBytes(StandardCharsets.UTF_8));
        } catch (Exception impossible) {
            throw new IllegalStateException(impossible);
        }
    }

    private static String hex(byte[] bytes) {
        return HexFormat.of().formatHex(bytes);
    }
}
