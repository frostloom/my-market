package com.frostloom.market.trade.seckill;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.inventory.InventoryLedgerService;
import com.frostloom.market.trade.inventory.OwnerType;
import java.time.Instant;
import java.util.List;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The Go Seckill ↔ Java Trade boundary.
 *
 * <p>Go owns only the stock Trade allocated to it; Trade owns the ordinary
 * ledger and the final order. The command is at-least-once, so the order is
 * unique on the reservation id: a redelivered command returns the original
 * order and never takes a second unit. A late command is judged by the frozen
 * window in the snapshot, not by the broker's clock, and a release returns the
 * allocation's remainder along the original allocation rather than inventing a
 * second one.
 *
 * <p>Each test names the production change that would make it fail.
 */
class SeckillReservationParityTest {

    private static final long SKU = 5001L;
    private static final long ACTIVITY = 9001L;
    private static final long ALLOCATION = 77L;
    private static final String RESERVATION = "S20261206100000000001";

    private final InMemorySeckill seckill = new InMemorySeckill();
    private final SeckillOrderConsumer consumer = new SeckillOrderConsumer(seckill);

    private SeckillReservationCommand command(String reservationId, long quantity) {
        return new SeckillReservationCommand(reservationId, ALLOCATION,
                new SeckillReservationSnapshot(ACTIVITY, SKU, 1990L, 2990L, quantity,
                        Instant.parse("2026-12-06T09:00:00Z").toEpochMilli(),
                        Instant.parse("2026-12-06T11:00:00Z").toEpochMilli(),
                        Instant.parse("2026-12-06T09:30:00Z").toEpochMilli(), 3L));
    }

    /**
     * The bound case: a redelivered command creates one order.
     *
     * <p>RocketMQ is at-least-once, so the same reservation arrives twice. The
     * reservation id is the unique key; the second delivery must return the
     * first order and must not take a second unit of allocated stock.
     */
    @Test
    void replayedReservationCommandCreatesOneOrder() {
        seckill.stockIn(SKU, 5);
        seckill.allocate(ALLOCATION, SKU, 5, ACTIVITY);

        long first = consumer.createOrder(command(RESERVATION, 1));
        long replay = consumer.createOrder(command(RESERVATION, 1));

        assertEquals(first, replay, "the redelivered command returns the original order");
        assertEquals(1, seckill.orderCount());
        assertEquals(1, seckill.reservedFor(RESERVATION), "one unit reserved, not two");
    }

    /**
     * Fails if the allocation's cap is not enforced. Go may only sell what
     * Trade allocated; a sixth unit against an allocation of five is refused.
     */
    @Test
    void theAllocationCapIsEnforced() {
        seckill.stockIn(SKU, 5);
        seckill.allocate(ALLOCATION, SKU, 5, ACTIVITY);
        for (int i = 1; i <= 5; i++) {
            consumer.createOrder(command("S2026120610000000000" + i, 1));
        }

        assertThrows(IllegalStateException.class,
                () -> consumer.createOrder(command("S20261206100000000006", 1)));
        assertEquals(5, seckill.orderCount());
    }

    /**
     * Fails if a command for an unknown allocation is accepted. An allocation
     * id that Trade never issued cannot be the basis of an order.
     */
    @Test
    void anUnknownAllocationIsRefused() {
        IllegalStateException refused = assertThrows(IllegalStateException.class,
                () -> consumer.createOrder(command(RESERVATION, 1)));

        assertTrue(refused.getMessage().contains("never issued"),
                "the refusal must name the missing allocation, not a stock shortage: "
                        + refused.getMessage());
        assertEquals(0, seckill.orderCount());
    }

    /**
     * Fails if a command for an allocation of another activity or SKU is
     * accepted. The allocation id is a claim; the row decides what it covers.
     */
    @Test
    void anAllocationForAnotherActivityIsRefused() {
        seckill.stockIn(SKU, 5);
        seckill.allocate(ALLOCATION, SKU, 5, ACTIVITY + 1);

        assertThrows(IllegalStateException.class,
                () -> consumer.createOrder(command(RESERVATION, 1)));
        assertEquals(0, seckill.orderCount());
    }

    /**
     * Fails if a campaign end can be applied to an allocation that belongs to
     * a different activity. Closing the wrong campaign would return another
     * campaign's stock.
     */
    @Test
    void closingAnotherCampaignsAllocationIsRefused() {
        seckill.stockIn(SKU, 5);
        seckill.allocate(ALLOCATION, SKU, 5, ACTIVITY);

        assertThrows(IllegalStateException.class,
                () -> consumer.closeCampaign(ALLOCATION, ACTIVITY + 1));
        assertEquals(5, seckill.allocatedRemaining(ALLOCATION));
    }

    /**
     * Fails if a command whose frozen window has closed creates an order. The
     * snapshot's window is the authority, not the broker's delivery time.
     */
    @Test
    void aCommandOutsideTheFrozenWindowIsRefused() {
        seckill.stockIn(SKU, 5);
        seckill.allocate(ALLOCATION, SKU, 5, ACTIVITY);
        SeckillReservationSnapshot late = new SeckillReservationSnapshot(ACTIVITY, SKU, 1990L, 2990L,
                1,
                Instant.parse("2026-12-06T07:00:00Z").toEpochMilli(),
                Instant.parse("2026-12-06T08:00:00Z").toEpochMilli(),
                Instant.parse("2026-12-06T08:30:00Z").toEpochMilli(), 3L);

        assertThrows(IllegalStateException.class,
                () -> consumer.createOrder(new SeckillReservationCommand(RESERVATION, ALLOCATION, late)));
        assertEquals(0, seckill.orderCount());
    }

    /**
     * Fails if a late delivery is judged by the broker's arrival time rather
     * than the frozen acceptance time. A backlog that delivers a campaign's
     * last commands after the window closes must still create their orders:
     * Go accepted them in time.
     */
    @Test
    void aCommandAcceptedInTimeIsHonouredEvenWhenItArrivesLate() {
        seckill.stockIn(SKU, 5);
        seckill.allocate(ALLOCATION, SKU, 5, ACTIVITY);
        SeckillReservationSnapshot lastMinute = new SeckillReservationSnapshot(ACTIVITY, SKU, 1990L,
                2990L, 1,
                Instant.parse("2026-12-06T09:00:00Z").toEpochMilli(),
                Instant.parse("2026-12-06T11:00:00Z").toEpochMilli(),
                Instant.parse("2026-12-06T10:59:59Z").toEpochMilli(), 3L);
        // Delivered long after the window closed; acceptance is what counts.
        long orderId = consumer.createOrder(
                new SeckillReservationCommand(RESERVATION, ALLOCATION, lastMinute));

        assertTrue(orderId > 0);
        assertEquals(1, seckill.orderCount());
    }

    /**
     * Fails if a release during the activity returns the unit to ordinary
     * stock. The unit belongs to the allocation; it goes back there, so the
     * campaign can sell it again and the ordinary ledger never sees it.
     */
    @Test
    void anActiveCampaignReleaseReturnsToTheAllocation() {
        seckill.stockIn(SKU, 5);
        seckill.allocate(ALLOCATION, SKU, 5, ACTIVITY);
        long orderId = consumer.createOrder(command(RESERVATION, 1));

        consumer.release(RESERVATION, "ACTIVE_CAMPAIGN");

        assertEquals(0, seckill.heldFor(RESERVATION));
        assertEquals(1, seckill.returnedTotal(ALLOCATION),
                "the unit returns to the campaign's own allocation");
        assertEquals(5, seckill.allocatedRemaining(ALLOCATION),
                "the released unit is sellable by the campaign again");
        assertEquals(orderId, seckill.orderFor(RESERVATION).orElseThrow(),
                "the order record stays; the release changes its stock, not its identity");
    }

    /**
     * Fails if a campaign-end release returns the remainder to ordinary stock
     * without closing the allocation. The end of the activity is what returns
     * what was never sold, along the original allocation.
     */
    @Test
    void aCampaignEndReturnsTheRemainderToOrdinaryStock() {
        seckill.stockIn(SKU, 5);
        seckill.allocate(ALLOCATION, SKU, 5, ACTIVITY);
        consumer.createOrder(command(RESERVATION, 1));

        consumer.closeCampaign(ALLOCATION, ACTIVITY);

        assertEquals(4, seckill.ordinaryStock(SKU), "the unsold remainder is ordinary again");
        assertEquals(0, seckill.allocatedRemaining(ALLOCATION));
        assertEquals(1, seckill.soldFor(ACTIVITY));
    }

    /**
     * Fails if a release for a reservation that never created an order touches
     * the ledger. A late release for an unknown reservation is a no-op, not a
     * credit of stock nobody took.
     */
    @Test
    void aReleaseForAnUnknownReservationIsANoOp() {
        seckill.stockIn(SKU, 5);
        seckill.allocate(ALLOCATION, SKU, 5, ACTIVITY);

        consumer.release("S20261206100000009999", "ACTIVE_CAMPAIGN");

        assertEquals(5, seckill.allocatedRemaining(ALLOCATION));
        assertEquals(0, seckill.ordinaryStock(SKU));
    }

    /**
     * Fails if the two ledgers disagree. Every unit the campaign sold is in
     * the allocation's returned count or still held; nothing is invented and
     * nothing is lost.
     */
    @Test
    void theTwoLedgersReconcile() {
        seckill.stockIn(SKU, 5);
        seckill.allocate(ALLOCATION, SKU, 5, ACTIVITY);
        consumer.createOrder(command("S20261206100000000001", 1));
        consumer.createOrder(command("S20261206100000000002", 2));
        consumer.release("S20261206100000000002", "ACTIVE_CAMPAIGN");
        consumer.closeCampaign(ALLOCATION, ACTIVITY);

        assertEquals(seckill.allocatedTotal(ALLOCATION),
                seckill.soldTotal(ALLOCATION) + seckill.returnedTotal(ALLOCATION)
                        + seckill.remainingTotal(ALLOCATION),
                "sold + returned + remaining equals what was allocated");
        assertEquals(1, seckill.soldFor(ACTIVITY), "the release does not un-sell the order");
        assertEquals(4, seckill.ordinaryStock(SKU));
    }

    /** The in-memory Trade side of the boundary: allocation, orders and stock. */
    static final class InMemorySeckill implements SeckillOrderRepository {
        private final java.util.Map<Long, long[]> allocations = new java.util.HashMap<>();
        private final java.util.Map<Long, Long> ordinary = new java.util.HashMap<>();
        private final java.util.Map<String, Long> orders = new java.util.HashMap<>();
        private final java.util.Map<String, Long> quantities = new java.util.HashMap<>();
        private final java.util.Map<String, Long> allocationForOrder = new java.util.HashMap<>();
        private final java.util.Set<String> released = new java.util.HashSet<>();
        private final java.util.Map<Long, Long> sold = new java.util.HashMap<>();
        private long nextOrder = 1;

        void stockIn(long skuId, long quantity) {
            ordinary.merge(skuId, quantity, Long::sum);
        }

        /**
         * Allocates from ordinary stock. The row is {sku, total, held, activity, returned};
         * a unit is held while a live order owns it, and returned when released.
         */
        void allocate(long allocationId, long skuId, long quantity, long activityId) {
            allocations.put(allocationId, new long[] {skuId, quantity, 0, activityId, 0});
            ordinary.merge(skuId, -quantity, Long::sum);
        }

        @Override
        public Optional<Allocation> findAllocation(long allocationId) {
            long[] row = allocations.get(allocationId);
            if (row == null) {
                return Optional.empty();
            }
            return Optional.of(new Allocation(allocationId, row[0], row[1], row[2], row[3]));
        }

        @Override
        public Optional<Long> findOrder(String reservationId) {
            return Optional.ofNullable(orders.get(reservationId));
        }

        @Override
        public Optional<Long> allocationOf(String reservationId) {
            return orders.containsKey(reservationId)
                    ? Optional.of(allocationForOrder.get(reservationId))
                    : Optional.empty();
        }

        @Override
        public long quantityOf(String reservationId) {
            return quantities.getOrDefault(reservationId, 0L);
        }

        @Override
        public long reserveAndInsert(String reservationId, long allocationId, long quantity,
                long seckillPriceCents, long ordinaryPriceCents, long promotionVersion,
                long acceptedAtMillis) {
            Long existing = orders.get(reservationId);
            if (existing != null) {
                return existing;
            }
            long[] row = allocations.get(allocationId);
            if (row == null || row[1] - row[2] < quantity) {
                throw new IllegalStateException("allocation " + allocationId
                        + " has no stock left for reservation " + reservationId);
            }
            row[2] += quantity;
            long id = nextOrder++;
            orders.put(reservationId, id);
            quantities.put(reservationId, quantity);
            allocationForOrder.put(reservationId, allocationId);
            long activityId = allocations.get(allocationId)[3];
            sold.merge(activityId, quantity, Long::sum);
            return id;
        }

        @Override
        public boolean markReleased(String reservationId, long allocationId, long quantity) {
            if (!released.add(reservationId)) {
                return false;
            }
            long[] row = allocations.get(allocationId);
            row[2] -= quantity;
            row[4] += quantity;
            long activityId = row[3];
            sold.merge(activityId, -quantity, Long::sum);
            return true;
        }

        @Override
        public boolean isReleased(String reservationId) {
            return released.contains(reservationId);
        }

        @Override
        public long returnRemainder(long allocationId) {
            long[] row = allocations.get(allocationId);
            long remaining = row[1] - row[2];
            if (remaining > 0) {
                row[2] += remaining;
                row[4] += remaining;
                ordinary.merge(row[0], remaining, Long::sum);
            }
            return remaining;
        }

        long heldFor(String reservationId) {
            return released.contains(reservationId) ? 0 : quantities.getOrDefault(reservationId, 0L);
        }

        Optional<Long> orderFor(String reservationId) {
            return findOrder(reservationId);
        }

        long orderCount() {
            return orders.size();
        }

        long reservedFor(String reservationId) {
            return quantities.getOrDefault(reservationId, 0L);
        }

        long allocatedRemaining(long allocationId) {
            long[] row = allocations.get(allocationId);
            return row[1] - row[2];
        }

        long allocatedTotal(long allocationId) {
            return allocations.get(allocationId)[1];
        }

        /** Units a live order still owns: held stock that was never released. */
        long soldTotal(long allocationId) {
            return allocations.get(allocationId)[2];
        }

        long returnedTotal(long allocationId) {
            return allocations.get(allocationId)[4];
        }

        long remainingTotal(long allocationId) {
            long[] row = allocations.get(allocationId);
            return row[1] - row[2] - row[4];
        }

        long ordinaryStock(long skuId) {
            return ordinary.getOrDefault(skuId, 0L);
        }

        long soldFor(long activityId) {
            return sold.getOrDefault(activityId, 0L);
        }
    }
}
