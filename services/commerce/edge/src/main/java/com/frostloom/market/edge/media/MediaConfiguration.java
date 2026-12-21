package com.frostloom.market.edge.media;

import com.frostloom.market.media.JdbcMediaRepository;
import com.frostloom.market.media.MediaRepository;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class MediaConfiguration {

    @Bean
    public MediaRepository mediaRepository(DataSource dataSource) {
        return new JdbcMediaRepository(dataSource);
    }
}
