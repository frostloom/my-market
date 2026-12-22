package com.frostloom.market.media;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.Statement;
import java.util.HashMap;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/** Object storage metadata plus external bytes keep the original read contract. */
@Testcontainers
class ObjectStorageMediaRepositoryTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    @Test
    void metadataAndExternalBytesWorkTogetherAndInlineRowsRemainReadable() throws Exception {
        DriverManagerDataSource dataSource = new DriverManagerDataSource(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String resource : new String[]{
                    "db/migration/V11__media_objects.sql",
                    "db/migration/V15__media_object_external_storage.sql"}) {
                apply(statement, resource);
            }
        }
        InMemoryBlobStore blobs = new InMemoryBlobStore();
        ObjectStorageMediaRepository repository =
                new ObjectStorageMediaRepository(dataSource, blobs);
        byte[] bytes = new byte[]{1, 2, 3, 4};

        repository.save(new MediaObject("media-1", "buyer-1", "image/png", bytes.length, bytes));

        assertEquals(bytes.length, blobs.objects.get("media-1").length);
        MediaObject found = repository.find("media-1").orElseThrow();
        assertEquals("buyer-1", found.ownerSubjectId());
        assertEquals("image/png", found.contentType());
        assertEquals(bytes.length, found.sizeBytes());
        org.junit.jupiter.api.Assertions.assertArrayEquals(bytes, found.bytes());
        assertFalse(repository.find("missing").isPresent());

        byte[] legacy = new byte[]{9, 8};
        new JdbcTemplate(dataSource).update(
                "INSERT INTO media_object (id, owner_subject_id, content_type, size_bytes, bytes)"
                        + " VALUES (?, ?, ?, ?, ?)",
                "legacy-1", "buyer-2", "image/png", legacy.length, legacy);
        assertTrue(repository.find("legacy-1").isPresent());
        org.junit.jupiter.api.Assertions.assertArrayEquals(
                legacy, repository.find("legacy-1").orElseThrow().bytes());
    }

    private static void apply(Statement statement, String resource) throws Exception {
        try (InputStream stream = ObjectStorageMediaRepositoryTest.class
                .getClassLoader().getResourceAsStream(resource)) {
            if (stream == null) {
                throw new IllegalStateException(resource + " is missing");
            }
            String sql = new String(stream.readAllBytes(), StandardCharsets.UTF_8);
            for (String part : sql.replaceAll("(?m)^--.*$", "").split(";")) {
                String trimmed = part.trim();
                if (!trimmed.isEmpty()) {
                    statement.execute(trimmed);
                }
            }
        }
    }

    private static final class InMemoryBlobStore implements MediaBlobStore {
        private final Map<String, byte[]> objects = new HashMap<>();

        @Override
        public void put(String id, byte[] bytes) {
            objects.put(id, bytes.clone());
        }

        @Override
        public byte[] get(String id) {
            byte[] bytes = objects.get(id);
            if (bytes == null) {
                throw new java.util.NoSuchElementException("missing " + id);
            }
            return bytes.clone();
        }

        @Override
        public void delete(String id) {
            objects.remove(id);
        }
    }
}
