package com.frostloom.market.media;

import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/** JDBC persistence for uploaded media objects. */
public final class JdbcMediaRepository implements MediaRepository {

    private final JdbcTemplate jdbc;

    public JdbcMediaRepository(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public void save(MediaObject object) {
        jdbc.update(
                "INSERT INTO media_object (id, owner_subject_id, content_type, size_bytes, bytes)"
                        + " VALUES (?, ?, ?, ?, ?)",
                object.id(), object.ownerSubjectId(), object.contentType(), object.sizeBytes(),
                object.bytes());
    }

    @Override
    public Optional<MediaObject> find(String id) {
        List<MediaObject> rows = jdbc.query(
                "SELECT id, owner_subject_id, content_type, size_bytes, bytes"
                        + " FROM media_object WHERE id = ?",
                (rs, rowNum) -> new MediaObject(rs.getString("id"),
                        rs.getString("owner_subject_id"), rs.getString("content_type"),
                        rs.getLong("size_bytes"), rs.getBytes("bytes")),
                id);
        return rows.stream().findFirst();
    }
}
