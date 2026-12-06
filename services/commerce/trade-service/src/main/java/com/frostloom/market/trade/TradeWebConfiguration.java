package com.frostloom.market.trade;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.frostloom.market.trade.checkout.BeneficiaryWorkspacePort;
import com.frostloom.market.trade.checkout.CartService;
import com.frostloom.market.trade.checkout.CheckoutService;
import com.frostloom.market.trade.checkout.JdbcCartRepository;
import com.frostloom.market.trade.checkout.JdbcCheckoutRepository;
import com.frostloom.market.trade.checkout.JdbcInventoryPort;
import com.frostloom.market.trade.checkout.JdbcOfferReader;
import com.frostloom.market.trade.checkout.JdbcOutboxPort;
import com.frostloom.market.trade.inventory.InventoryLedgerService;
import com.frostloom.market.trade.order.JdbcOrderReader;
import com.frostloom.market.trade.payment.CallbackPayloads;
import com.frostloom.market.trade.payment.CallbackSignatures;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.util.OptionalLong;
import javax.sql.DataSource;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Wires the shopping application services over their JDBC adapters.
 *
 * <p>Everything here is conditional on a datasource. Without one the process
 * still starts, answers its probes and refuses business — the same fail-closed
 * shape as the payment wiring in {@link TradeConfiguration}.
 *
 * <p>Two adapters carry decisions worth stating here:
 *
 * <ul>
 *   <li>{@link JdbcOfferReader} reads the catalog with the {@code trade}
 *       account's read-only grant on {@code product} and {@code sku_price}. It
 *       is a grant, not a join: the catalog module keeps the write.
 *   <li>The beneficiary workspace is deliberately absent. This release has no
 *       workspace membership to resolve, so an AI line is refused at preview
 *       (409) rather than credited to a guessed tenant. Physical goods are
 *       unaffected.
 * </ul>
 */
@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class TradeWebConfiguration {

    @Bean
    public InventoryLedgerService inventoryLedger(DataSource dataSource) {
        return new InventoryLedgerService(dataSource);
    }

    @Bean
    public JdbcCartRepository cartRepository(DataSource dataSource) {
        return new JdbcCartRepository(dataSource);
    }

    @Bean
    public CartService cartService(JdbcCartRepository carts) {
        return new CartService(carts);
    }

    @Bean
    public JdbcOfferReader offerReader(DataSource dataSource) {
        return new JdbcOfferReader(dataSource);
    }

    @Bean
    public JdbcCheckoutRepository checkoutRepository(DataSource dataSource) {
        return new JdbcCheckoutRepository(dataSource);
    }

    @Bean
    public JdbcOutboxPort checkoutOutbox(DataSource dataSource) {
        return new JdbcOutboxPort(dataSource);
    }

    @Bean
    public JdbcInventoryPort checkoutInventory(InventoryLedgerService ledger) {
        return new JdbcInventoryPort(ledger);
    }

    /**
     * No workspace to grant an AI entitlement to.
     *
     * <p>An empty answer makes checkout refuse an AI line with a 409 and a
     * reason. Returning a made-up id would credit whichever tenant that id
     * happened to name.
     */
    @Bean
    public BeneficiaryWorkspacePort beneficiaryWorkspaces() {
        return subjectId -> OptionalLong.empty();
    }

    @Bean
    public CheckoutService checkoutService(JdbcCartRepository carts, JdbcOfferReader offers,
            JdbcCheckoutRepository checkouts, JdbcInventoryPort inventory, JdbcOutboxPort outbox,
            BeneficiaryWorkspacePort workspaces) {
        return new CheckoutService(carts, offers, checkouts, inventory, outbox, Clock.systemUTC(),
                workspaces);
    }

    @Bean
    public JdbcOrderReader orderReader(DataSource dataSource) {
        return new JdbcOrderReader(dataSource);
    }

    /**
     * The callback signature checker.
     *
     * <p>The secret is the provider's, shared with the deployment (the Go BFF
     * reads the same {@code PAY_CALLBACK_SECRET}). A missing secret yields a
     * checker that refuses every callback, so a deployment that forgot it
     * refuses settlements loudly instead of accepting unsigned ones — the
     * endpoint stays reachable and answers 401, which the provider logs.
     */
    @Bean
    public CallbackSignatures callbackSignatures(
            @Value("${market.payment.callback-secret:}") String secret) {
        return secret.isBlank()
                ? CallbackSignatures.disabled()
                : new CallbackSignatures(secret.getBytes(StandardCharsets.UTF_8));
    }

    /** The provider's wire format, kept out of the controller. */
    @Bean
    public CallbackPayloads callbackPayloads(ObjectMapper json) {
        return new CallbackPayloads(json);
    }
}
