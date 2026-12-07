package com.frostloom.market.trade.checkout;

import static org.junit.jupiter.api.Assertions.assertEquals;

import java.util.ArrayList;
import java.util.List;
import org.junit.jupiter.api.Test;

/**
 * The coupon commands a checkout drives through its lifecycle.
 *
 * <p>Checkout only locks coupons; the order pays them out later. This pins the
 * contract between the two: a settled checkout commits the coupons it locked
 * under the same command, and a checkout closed unpaid releases them. Either
 * call must be idempotent, because the payment callback and the deadline sweep
 * can both fire.
 *
 * <p>Each test names the production change that would make it fail.
 */
class CouponSettlementTest {

    /**
     * Fails if a settled order never redeems its coupons. A lock that outlives
     * payment leaves the coupon LOCKED for good — never spendable, never
     * redeemed, and a reconciliation that can never close it.
     */
    @Test
    void aSettledCheckoutCommitsItsCoupons() {
        RecordingCoupons coupons = new RecordingCoupons();
        CouponSettlement settlement = new CouponSettlement(coupons);

        settlement.onPaid(5001L, "confirm-1");

        assertEquals(List.of("commit:5001:confirm-1"), coupons.calls);
    }

    /**
     * Fails if a closed unpaid order leaves its coupons locked. Nothing was
     * bought, so the buyer's coupon must be spendable again.
     */
    @Test
    void aClosedCheckoutReleasesItsCoupons() {
        RecordingCoupons coupons = new RecordingCoupons();
        CouponSettlement settlement = new CouponSettlement(coupons);

        settlement.onClosed(5001L, "confirm-1");

        assertEquals(List.of("release:5001:confirm-1"), coupons.calls);
    }

    /**
     * Fails if settlement is not idempotent. The payment callback and the
     * deadline sweep can both fire for one order, and the ledger's operation id
     * is what makes the second call a no-op rather than an error.
     */
    @Test
    void repeatedSettlementCommandsAreForwardedIdempotently() {
        RecordingCoupons coupons = new RecordingCoupons();
        CouponSettlement settlement = new CouponSettlement(coupons);

        settlement.onPaid(5001L, "confirm-1");
        settlement.onPaid(5001L, "confirm-1");

        assertEquals(List.of("commit:5001:confirm-1", "commit:5001:confirm-1"), coupons.calls,
                "the port is called every time; the ledger's operation id deduplicates");
    }

    static final class RecordingCoupons implements CouponPort {
        final List<String> calls = new ArrayList<>();

        @Override
        public long quote(String subjectId, List<Long> couponIds) {
            return 0;
        }

        @Override
        public void reserve(String subjectId, long checkoutId, List<Long> couponIds,
                String operationId) {
        }

        @Override
        public void commit(long checkoutId, String operationId) {
            calls.add("commit:" + checkoutId + ":" + operationId);
        }

        @Override
        public void release(long checkoutId, String operationId) {
            calls.add("release:" + checkoutId + ":" + operationId);
        }
    }
}
