package com.frostloom.market.edge.catalog;

import com.frostloom.market.catalog.JdbcCatalogRepository;
import com.frostloom.market.catalog.ProductApplicationService;
import com.frostloom.market.pricing.JdbcPriceRepository;
import com.frostloom.market.pricing.PriceBook;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnBean;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Wires the catalog application service into the edge context.
 *
 * <p>The edge owns the merchant-facing product endpoints because it already
 * depends on commerce-core and already serves the merchant's other commands.
 * The adapters write the {@code commerce} schema, which is the account the edge
 * connects with; Trade reads the same tables with a read-only grant.
 *
 * <p>Conditional on a datasource: without one the process still boots and
 * answers its probes, and the product endpoints simply are not there.
 */
@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class CatalogConfiguration {

    @Bean
    public JdbcCatalogRepository catalogRepository(DataSource dataSource) {
        return new JdbcCatalogRepository(dataSource);
    }

    @Bean
    public JdbcPriceRepository priceRepository(DataSource dataSource) {
        return new JdbcPriceRepository(dataSource);
    }

    @Bean
    @ConditionalOnBean(JdbcCatalogRepository.class)
    public ProductApplicationService productApplicationService(JdbcCatalogRepository catalog,
            JdbcPriceRepository prices) {
        return new ProductApplicationService(catalog, prices);
    }

    @Bean
    public PriceBook priceBook(JdbcPriceRepository prices) {
        return new PriceBook(prices);
    }
}
