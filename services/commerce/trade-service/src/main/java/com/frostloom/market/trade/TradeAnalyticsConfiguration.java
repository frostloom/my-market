package com.frostloom.market.trade;

import com.frostloom.market.analytics.AnalyticsFactOutbox;
import com.frostloom.market.analytics.JdbcAnalyticsFactOutbox;
import com.frostloom.market.trade.analytics.JdbcTradeFactRecorder;
import com.frostloom.market.trade.analytics.TradeFactRecorder;
import com.frostloom.market.trade.checkout.CheckoutService;
import java.util.function.Supplier;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * Wires the analytics outbox writer and the trade fact recorder.
 *
 * <p>The outbox insert joins whatever transaction the caller opened on the
 * trade datasource: a rolled-back checkout, payment or refund leaves no fact.
 * The relay is registered separately by {@link AnalyticsKafkaConfiguration}
 * and only when a broker is configured; without one, rows remain PENDING.
 */
@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class TradeAnalyticsConfiguration {

    @Bean
    public AnalyticsFactOutbox analyticsFactOutbox(DataSource dataSource) {
        return new JdbcAnalyticsFactOutbox(dataSource);
    }

    @Bean
    public TradeFactRecorder tradeFactRecorder(DataSource dataSource, AnalyticsFactOutbox outbox) {
        return new JdbcTradeFactRecorder(dataSource, outbox);
    }

    @Bean
    public CheckoutService.CheckoutTransactions checkoutTransactions(DataSource dataSource) {
        TransactionTemplate template = new TransactionTemplate(
                new DataSourceTransactionManager(dataSource));
        return new CheckoutService.CheckoutTransactions() {
            @Override
            public <T> T inTransaction(Supplier<T> body) {
                return template.execute(status -> body.get());
            }
        };
    }
}
