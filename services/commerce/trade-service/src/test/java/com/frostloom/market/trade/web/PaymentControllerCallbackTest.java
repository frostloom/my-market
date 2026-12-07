package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.messaging.outbox.OutboxEvent;
import com.frostloom.market.trade.payment.CallbackSignatures;
import com.frostloom.market.trade.payment.CheckoutPort;
import com.frostloom.market.trade.payment.DeadlineTaskRepository;
import com.frostloom.market.trade.payment.InvalidCallbackSignatureException;
import com.frostloom.market.trade.payment.OutboxRepository;
import com.frostloom.market.trade.payment.PaymentAttempt;
import com.frostloom.market.trade.payment.PaymentRepository;
import com.frostloom.market.trade.payment.PaymentService;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HexFormat;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;
import org.junit.jupiter.api.Test;

/**
 * The provider callback at the controller.
 *
 * <p>The callback is the only anonymous business endpoint. The service already
 * checks that the claimed amount matches the stored attempt, but it trusts the
 * caller to name the attempt and the status — so without a signature, anyone
 * who can reach the port settles any pending order for free. The raw bytes
 * exist only at the controller, so the check belongs here, before the body is
 * parsed.
 *
 * <p>Each test names the production change that would make it fail.
 */
class PaymentControllerCallbackTest {

    private static final byte[] SECRET =
            "0123456789abcdef0123456789abcdef".getBytes(StandardCharsets.US_ASCII);
    private static final Clock CLOCK =
            Clock.fixed(Instant.parse("2026-12-06T10:00:00Z"), ZoneOffset.UTC);

    private final Store store = new Store();
    private final PaymentService service =
            new PaymentService(store, store, store, store, Runnable::run, CLOCK);
    private final PaymentController controller = new PaymentController(service,
            new CallbackSignatures(SECRET),
            new com.frostloom.market.trade.payment.CallbackPayloads(
                    new com.fasterxml.jackson.databind.ObjectMapper()));

    private static final String BODY =
            "{\"provider\":\"mock\",\"tradeId\":7,\"amountCents\":4780,\"status\":\"SUCCESS\"}";

    /**
     * Fails if the signature is not checked: the settlement below would run and
     * the caller never proved it was the provider.
     */
    @Test
    void anUnsignedCallbackDoesNotSettle() {
        assertThrows(InvalidCallbackSignatureException.class,
                () -> controller.callback(BODY.getBytes(StandardCharsets.UTF_8), null));

        assertTrue(store.saved.isEmpty(), "an unsigned callback reached the service");
    }

    /** Fails if a body tampered with after signing is accepted. */
    @Test
    void aTamperedCallbackDoesNotSettle() {
        String signature = sign(BODY);
        String tampered = BODY.replace("4780", "1");

        assertThrows(InvalidCallbackSignatureException.class,
                () -> controller.callback(tampered.getBytes(StandardCharsets.UTF_8), signature));

        assertTrue(store.saved.isEmpty(), "a tampered callback reached the service");
    }

    /**
     * Fails if a correctly signed callback is refused — the provider could
     * never settle an order, and the whole purchase path would stop at PAID.
     */
    @Test
    void aSignedCallbackSettles() {
        controller.callback(BODY.getBytes(StandardCharsets.UTF_8), sign(BODY));

        assertTrue(store.saved.contains("SUCCEEDED"),
                "the signed callback did not settle; saves were " + store.saved);
    }

    private static String sign(String body) {
        try {
            Mac mac = Mac.getInstance("HmacSHA256");
            mac.init(new SecretKeySpec(SECRET, "HmacSHA256"));
            return HexFormat.of().formatHex(mac.doFinal(body.getBytes(StandardCharsets.UTF_8)));
        } catch (java.security.GeneralSecurityException impossible) {
            throw new IllegalStateException(impossible);
        }
    }

    /**
     * The payment store the callback acts on, recording every status it was
     * asked to persist.
     *
     * <p>One class for the four ports because the real store is one class too
     * ({@code JdbcPaymentStore}); the callback's effect is a single
     * {@code save}, which is what a test needs to see.
     */
    static final class Store implements PaymentRepository, CheckoutPort, OutboxRepository,
            DeadlineTaskRepository {

        final List<String> saved = new ArrayList<>();
        private final Map<Long, PaymentAttempt> attempts = new HashMap<>();

        Store() {
            attempts.put(7L, new PaymentAttempt(7L, 1L, "subject-1", 4780L, 1L, null,
                    "PENDING", 0L));
        }

        @Override
        public Optional<PaymentAttempt> findByIdemKey(String subjectId, String idemKey) {
            return Optional.empty();
        }

        @Override
        public Optional<PaymentAttempt> findAttempt(long tradeId) {
            return Optional.ofNullable(attempts.get(tradeId));
        }

        @Override
        public PaymentAttempt save(PaymentAttempt attempt, String subjectId, String idemKey) {
            saved.add(attempt.status());
            attempts.put(attempt.tradeId(), attempt);
            return attempt;
        }

        @Override
        public int countSettled(long tradeId) {
            return (int) saved.stream().filter("SUCCEEDED"::equals).count();
        }

        @Override
        public String attemptStatus(long tradeId) {
            return findAttempt(tradeId).map(PaymentAttempt::status).orElse("");
        }

        @Override
        public String ownerSubjectId(long checkoutId) {
            return "subject-1";
        }

        @Override
        public long quoteVersion(long checkoutId) {
            return 1L;
        }

        @Override
        public long payableCents(long checkoutId) {
            return 4780L;
        }

        @Override
        public String checkoutStatus(long checkoutId) {
            return "PENDING_PAYMENT";
        }

        @Override
        public void markPaid(long checkoutId) {
        }

        @Override
        public String confirmOperation(long checkoutId) {
            return "confirm-1";
        }

        @Override
        public void markClosed(long checkoutId) {
        }

        @Override
        public void commitStock(long checkoutId) {
        }

        @Override
        public void releaseStock(long checkoutId) {
        }

        @Override
        public void scheduleFulfillment(long checkoutId) {
        }

        @Override
        public void enqueue(OutboxEvent event) {
        }

        @Override
        public int countByAggregate(long aggregateId) {
            return 0;
        }

        @Override
        public int countByType(String eventType) {
            return 0;
        }

        @Override
        public long create(long checkoutId, Instant dueAt) {
            return 1L;
        }

        @Override
        public Optional<Task> findTask(long taskId) {
            return Optional.empty();
        }

        @Override
        public List<Task> dueBefore(Instant now) {
            return List.of();
        }

        @Override
        public void save(Task task) {
        }
    }
}
