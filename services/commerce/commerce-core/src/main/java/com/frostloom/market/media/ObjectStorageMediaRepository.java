package com.frostloom.market.media;

import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Keeps media metadata in MySQL and bytes in an object store. Existing rows
 * with inline bytes remain readable, which keeps the JDBC storage path as a
 * lossless migration fallback.
 */
public final class ObjectStorageMediaRepository implements MediaRepository {

    private final JdbcTemplate jdbc;
    private final MediaBlobStore blobs;

    public ObjectStorageMediaRepository(DataSource dataSource, MediaBlobStore blobs) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.blobs = blobs;
    }

    @Override
    public void save(MediaObject object) {
        jdbc.update(
                "INSERT INTO media_object (id, owner_subject_id, content_type, size_bytes, bytes)"
                        + " VALUES (?, ?, ?, ?, NULL)",
                object.id(), object.ownerSubjectId(), object.contentType(), object.sizeBytes());
        try {
            blobs.put(object.id(), object.bytes());
        } catch (RuntimeException failure) {
            try {
                jdbc.update("DELETE FROM media_object WHERE id = ?", object.id());
            } catch (RuntimeException ignored) {
                // The original object storage failure is the actionable one.
            }
            throw failure;
        }
    }

    @Override
    public Optional<MediaObject> find(String id) {
        List<StoredMedia> rows = jdbc.query(
                "SELECT id, owner_subject_id, content_type, size_bytes, bytes"
                        + " FROM media_object WHERE id = ?",
                (rs, rowNum) -> new StoredMedia(
                        rs.getString("id"), rs.getString("owner_subject_id"),
                        rs.getString("content_type"), rs.getLong("size_bytes"),
                        rs.getBytes("bytes")),
                id);
        Optional<StoredMedia> found = rows.stream().findFirst();
        if (found.isEmpty()) {
            return Optional.empty();
        }
        StoredMedia row = found.get();
        byte[] bytes = row.bytes();
        if (bytes == null || bytes.length == 0) {
            bytes = blobs.get(id);
        }
        return Optional.of(new MediaObject(
                row.id(), row.ownerSubjectId(), row.contentType(), row.sizeBytes(), bytes));
    }

    private record StoredMedia(String id, String ownerSubjectId, String contentType,
            long sizeBytes, byte[] bytes) {
    }
}
