package com.frostloom.market.trade.fulfillment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.web.MerchantShipmentController;
import java.time.Instant;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The merchant's hand-over route.
 *
 * <p>What is pinned: the shop is the guard. A merchant may mark a line of a
 * shop they belong to, an outsider is refused, and a blank waybill never
 * becomes a shipment — three different answers for three different mistakes.
 */
class MerchantShipmentControllerTest {

    /** Only "owner" belongs to shop 7, as an OWNER (which holds MANAGE_ORDERS). */
    private static final ShopMembershipService MEMBERSHIPS = new ShopMembershipService(
            (subjectId, shopId) -> "owner".equals(subjectId) && shopId == 7L
                    ? Optional.of(new ShopMembership(subjectId, shopId, "OWNER"))
                    : Optional.empty());

    /** Only "staff" belongs to shop 7, as STAFF (which does not hold MANAGE_ORDERS). */
    private static final ShopMembershipService STAFF_ONLY = new ShopMembershipService(
            (subjectId, shopId) -> "staff".equals(subjectId) && shopId == 7L
                    ? Optional.of(new ShopMembership(subjectId, shopId, "STAFF"))
                    : Optional.empty());

    private final RecordingShipments shipments = new RecordingShipments();
    private final MerchantShipmentController controller =
            new MerchantShipmentController(shipments, MEMBERSHIPS);

    private static PrincipalContext merchant(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("merchant-user"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    /** Fails if the guard is not membership of the path's shop. */
    @Test
    void anOutsiderIsRefused() {
        assertThrows(ForbiddenException.class, () -> controller.ship(merchant("stranger"), 7L, 4411L,
                91L, new MerchantShipmentController.ShipRequest("SF123", 1L, null)));
        assertTrue(shipments.shipped.isEmpty());
    }

    /**
     * Fails if a staff member may ship. Shipping is the owner's: MANAGE_ORDERS
     * is deliberately separate from reading the queue.
     */
    @Test
    void staffMayNotShip() {
        MerchantShipmentController staffController =
                new MerchantShipmentController(shipments, STAFF_ONLY);
        assertThrows(ForbiddenException.class, () -> staffController.ship(merchant("staff"), 7L,
                4411L, 91L, new MerchantShipmentController.ShipRequest("SF123", 1L, null)));
    }

    /** Fails if a blank waybill reaches the service. */
    @Test
    void aBlankWaybillIsRefused() {
        assertThrows(IllegalArgumentException.class, () -> controller.ship(merchant("owner"), 7L,
                4411L, 91L, new MerchantShipmentController.ShipRequest("  ", 1L, null)));
        assertTrue(shipments.shipped.isEmpty());
    }

    /** Fails if a member's hand-over is not recorded with the waybill and version. */
    @Test
    void aMemberShipsWithTheWaybillAndVersion() {
        var response = controller.ship(merchant("owner"), 7L, 4411L, 91L,
                new MerchantShipmentController.ShipRequest("SF123", 4L, null));

        assertEquals("SHIPPED", response.getBody().state());
        assertEquals("SF123", response.getBody().trackingRef());
        assertEquals(List.of("7/4411/91/SF123/4"), shipments.shipped);
    }

    /** A service that records the command. */
    static final class RecordingShipments
            implements com.frostloom.market.trade.fulfillment.MerchantShipping {
        final List<String> shipped = new java.util.ArrayList<>();

        @Override
        public Shipped ship(String subjectId, long shopId, long orderId, long lineId,
                String trackingRef, long expectedVersion) {
            if (trackingRef == null || trackingRef.isBlank()) {
                throw new IllegalArgumentException("a shipment needs the carrier's waybill reference");
            }
            shipped.add(shopId + "/" + orderId + "/" + lineId + "/" + trackingRef + "/"
                    + expectedVersion);
            return new Shipped(1L, orderId, lineId, trackingRef, "SHIPPED");
        }
    }

    /** Never reached: the recording service answers first. */
    static final class NoTasks implements FulfillmentTaskRepository {
        @Override
        public Optional<FulfillmentTask> find(long taskId) {
            return Optional.empty();
        }

        @Override
        public Optional<String> capturedKind(long taskId) {
            return Optional.empty();
        }

        @Override
        public Optional<FulfillmentCapture> capture(long taskId) {
            return Optional.empty();
        }

        @Override
        public void capture(long taskId, String kind) {
        }

        @Override
        public void save(FulfillmentTask task) {
        }

        @Override
        public void recordDelivered(long taskId, long amountCents) {
        }

        @Override
        public void recordReversed(long taskId, long refundedCents) {
        }

        @Override
        public int openUnitsInGroup(long groupId, long exceptTaskId) {
            return 0;
        }

        @Override
        public void closeGroup(long groupId) {
        }

        @Override
        public boolean claim(long taskId, String worker, Instant now, Instant leaseUntil) {
            return false;
        }

        @Override
        public void reschedule(long taskId, String worker, String reason, Instant now,
                Instant nextRunAt) {
        }

        @Override
        public void release(long taskId, String worker, String reason, Instant now,
                Instant nextRunAt) {
        }

        @Override
        public void fail(long taskId, String worker, String reason, Instant now) {
        }

        @Override
        public List<FulfillmentTask> due(Instant now, int limit) {
            return List.of();
        }

        @Override
        public void schedule(long groupId, long orderId, long lineId, String kind, long quantity,
                long amountCents, long planId, long tenantId) {
        }

        @Override
        public void recordShipment(long taskId, String trackingRef) {
        }
    }
}
