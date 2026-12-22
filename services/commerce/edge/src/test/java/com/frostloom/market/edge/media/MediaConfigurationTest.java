package com.frostloom.market.edge.media;

import static org.junit.jupiter.api.Assertions.assertInstanceOf;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.media.JdbcMediaRepository;
import com.frostloom.market.media.ObjectStorageMediaRepository;
import javax.sql.DataSource;
import org.junit.jupiter.api.Test;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/** Storage selection stays explicit and fails fast on unknown configuration. */
class MediaConfigurationTest {

    private final DataSource dataSource = new DriverManagerDataSource(
            "jdbc:mysql://127.0.0.1:1/commerce", "commerce", "commerce");
    private final MediaConfiguration configuration = new MediaConfiguration();

    @Test
    void jdbcRemainsTheDefaultStorage() {
        assertInstanceOf(JdbcMediaRepository.class, configuration.mediaRepository(
                dataSource, "jdbc", "", "", "us-east-1", "", "", "media", 5));
    }

    @Test
    void s3SelectsTheObjectStorageRepository() {
        assertInstanceOf(ObjectStorageMediaRepository.class, configuration.mediaRepository(
                dataSource, "s3", "http://127.0.0.1:9000", "bucket", "us-east-1",
                "access", "secret", "media", 5));
    }

    @Test
    void unknownStorageFailsFast() {
        assertThrows(IllegalArgumentException.class, () -> configuration.mediaRepository(
                dataSource, "unknown", "", "", "us-east-1", "", "", "media", 5));
    }
}
