package com.frostloom.market.media;

import static org.junit.jupiter.api.Assertions.assertArrayEquals;
import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.time.Duration;
import java.util.HexFormat;
import java.util.NoSuchElementException;
import java.util.concurrent.atomic.AtomicReference;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;

/** S3-compatible store exercises path-style PUT/GET/DELETE and SigV4 headers. */
class S3MediaBlobStoreTest {

    private HttpServer server;
    private final AtomicReference<byte[]> stored = new AtomicReference<>();
    private final AtomicReference<String> authorization = new AtomicReference<>();
    private final AtomicReference<String> payloadHash = new AtomicReference<>();
    private final AtomicReference<String> requestPath = new AtomicReference<>();

    @BeforeEach
    void startServer() throws IOException {
        server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        server.createContext("/", this::handle);
        server.start();
    }

    @AfterEach
    void stopServer() {
        server.stop(0);
    }

    @Test
    void uploadsReadsAndDeletesWithoutChangingTheMediaContract() throws Exception {
        S3MediaBlobStore store = store();
        byte[] bytes = "image-bytes".getBytes(StandardCharsets.UTF_8);

        store.put("media-1", bytes);

        assertEquals("/test-bucket/media/media-1", requestPath.get());
        assertNotNull(authorization.get());
        assertTrue(authorization.get().startsWith(
                "AWS4-HMAC-SHA256 Credential=test-access/"));
        assertTrue(authorization.get().contains("/us-east-1/s3/aws4_request"));
        assertTrue(authorization.get().contains(
                "SignedHeaders=host;x-amz-content-sha256;x-amz-date"));
        assertEquals(sha256(bytes), payloadHash.get());
        assertArrayEquals(bytes, store.get("media-1"));
        store.delete("media-1");
        assertThrows(NoSuchElementException.class, () -> store.get("missing"));
    }

    private S3MediaBlobStore store() {
        int port = server.getAddress().getPort();
        return new S3MediaBlobStore(
                "http://127.0.0.1:" + port, "test-bucket", "us-east-1",
                "test-access", "test-secret", "media", Duration.ofSeconds(5));
    }

    private void handle(HttpExchange exchange) throws IOException {
        requestPath.set(exchange.getRequestURI().getRawPath());
        authorization.set(exchange.getRequestHeaders().getFirst("Authorization"));
        payloadHash.set(exchange.getRequestHeaders().getFirst("x-amz-content-sha256"));
        String method = exchange.getRequestMethod();
        if ("PUT".equals(method)) {
            stored.set(exchange.getRequestBody().readAllBytes());
            exchange.sendResponseHeaders(200, -1);
        } else if ("GET".equals(method)) {
            byte[] bytes = stored.get();
            if (bytes == null) {
                exchange.sendResponseHeaders(404, -1);
            } else {
                exchange.sendResponseHeaders(200, bytes.length);
                exchange.getResponseBody().write(bytes);
            }
        } else if ("DELETE".equals(method)) {
            stored.set(null);
            exchange.sendResponseHeaders(204, -1);
        } else {
            exchange.sendResponseHeaders(405, -1);
        }
        exchange.close();
    }

    private static String sha256(byte[] bytes) throws Exception {
        return HexFormat.of().formatHex(
                MessageDigest.getInstance("SHA-256").digest(bytes));
    }
}
