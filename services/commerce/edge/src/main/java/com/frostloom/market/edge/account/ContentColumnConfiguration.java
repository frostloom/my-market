package com.frostloom.market.edge.account;

import com.frostloom.market.content.ContentColumnRepository;
import com.frostloom.market.content.ContentProductReader;
import com.frostloom.market.content.JdbcContentColumnRepository;
import com.frostloom.market.content.JdbcContentProductReader;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class ContentColumnConfiguration {

    @Bean
    public ContentColumnRepository contentColumnRepository(DataSource dataSource) {
        return new JdbcContentColumnRepository(dataSource);
    }

    @Bean
    public ContentProductReader contentProductReader(DataSource dataSource) {
        return new JdbcContentProductReader(dataSource);
    }
}
