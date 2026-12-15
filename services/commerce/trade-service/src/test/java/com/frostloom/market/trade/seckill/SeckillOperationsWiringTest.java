package com.frostloom.market.trade.seckill;

import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.AfterSaleConfiguration;
import com.frostloom.market.trade.ReviewConfiguration;
import com.frostloom.market.trade.TradeAnalyticsConfiguration;
import com.frostloom.market.trade.TradeConfiguration;
import com.frostloom.market.trade.TradeSeckillConfiguration;
import org.junit.jupiter.api.Test;
import org.springframework.boot.test.context.runner.ApplicationContextRunner;

/**
 * Fail-closed wiring for the seckill operator view.
 *
 * <p>The reads need only Trade's datasource; the service also needs the audit
 * store, because closing a campaign writes a {@code governance_audit} row. Half
 * of that pair is not a degraded configuration — a service that could move stock
 * between ledgers without recording who asked is exactly what must not be wired.
 */
class SeckillOperationsWiringTest {

    private final ApplicationContextRunner context = new ApplicationContextRunner()
            .withUserConfiguration(TradeConfiguration.class, AfterSaleConfiguration.class,
                    ReviewConfiguration.class, TradeSeckillConfiguration.class,
                    TradeAnalyticsConfiguration.class)
            .withPropertyValues(
                    "spring.datasource.url=jdbc:mysql://127.0.0.1:1/trade?connectTimeout=50",
                    "spring.datasource.username=trade",
                    "spring.datasource.password=trade");

    /** Fails if the reads are wired without a ledger: they need only the datasource. */
    @Test
    void theReadsNeedOnlyADatasource() {
        context.run(app -> assertTrue(app.containsBean("seckillOperations"),
                "the campaign reads are Trade's own tables"));
    }

    /**
     * Fails if the audited service is wired without the ledger. Its close moves
     * stock between ledgers, and the audit row is the record of who asked.
     */
    @Test
    void theServiceNeedsTheAuditStore() {
        context.run(app -> {
            assertFalse(app.containsBean("seckillOperationsService"),
                    "no ledger, no audit, no campaign close");
        });
    }

    /** Fails if a configured ledger does not wire the service. */
    @Test
    void aLedgerWiresTheService() {
        context.withPropertyValues(
                "commerce.coupons.ledger-url=jdbc:mysql://127.0.0.1:1/commerce?connectTimeout=50",
                "commerce.coupons.ledger-username=commerce",
                "commerce.coupons.ledger-password=commerce").run(app -> {
                    assertTrue(app.containsBean("seckillOperationsService"));
                });
    }
}
