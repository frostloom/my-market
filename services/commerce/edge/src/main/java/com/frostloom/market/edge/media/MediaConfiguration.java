package com.frostloom.market.edge.media;

import com.frostloom.market.media.JdbcMediaRepository;
import com.frostloom.market.media.MediaRepository;
import com.frostloom.market.media.ObjectStorageMediaRepository;
import com.frostloom.market.media.S3MediaBlobStore;
import java.time.Duration;
import javax.sql.DataSource;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class MediaConfiguration {

    @Bean
    public MediaRepository mediaRepository(
            DataSource dataSource,
            @Value("${market.media.storage:jdbc}") String storage,
            @Value("${market.media.s3.endpoint:}") String endpoint,
            @Value("${market.media.s3.bucket:}") String bucket,
            @Value("${market.media.s3.region:us-east-1}") String region,
            @Value("${market.media.s3.access-key:}") String accessKey,
            @Value("${market.media.s3.secret-key:}") String secretKey,
            @Value("${market.media.s3.prefix:media}") String prefix,
            @Value("${market.media.s3.timeout-seconds:5}") long timeoutSeconds) {
        if ("s3".equalsIgnoreCase(storage)) {
            return new ObjectStorageMediaRepository(dataSource, new S3MediaBlobStore(
                    endpoint, bucket, region, accessKey, secretKey, prefix,
                    Duration.ofSeconds(timeoutSeconds)));
        }
        if (!"jdbc".equalsIgnoreCase(storage)) {
            throw new IllegalArgumentException("unknown media storage: " + storage);
        }
        return new JdbcMediaRepository(dataSource);
    }
}
