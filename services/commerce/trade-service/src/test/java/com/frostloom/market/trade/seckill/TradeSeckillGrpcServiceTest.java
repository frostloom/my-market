package com.frostloom.market.trade.seckill;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.grpc.Status;
import io.grpc.stub.StreamObserver;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.List;
import java.util.Optional;
import java.util.concurrent.atomic.AtomicReference;
import mall.v1.Order;
import org.junit.jupiter.api.Test;

/**
 * The Go-facing OrderService must preserve the frozen policy2 acceptance facts.
 *
 * <p>Every test names the production change that would make it fail.
 */
class TradeSeckillGrpcServiceTest {

    private static final Instant NOW = Instant.parse("2026-12-12T04:00:00Z");
    private final InMemoryOrders orders = new InMemoryOrders();
    private final TradeSeckillGrpcService service = new TradeSeckillGrpcService(
            new SeckillOrderConsumer(orders), orders, Clock.fixed(NOW, ZoneOffset.UTC));

    @Test
    void aManagedReservationCreatesTheTradeOrderAnchor() {
        orders.addAllocation(77L, 501L, 9001L, 3);

        Order.OrderReply reply = create(request().setPolicyVersion(2).setEventId("evt-1")
                .setActivityId(9001).setAllocationId(77).setPromotionVersion(4)
                .setAcceptedAtMs(NOW.minusSeconds(10).toEpochMilli())
                .setStartAtMs(NOW.minusSeconds(3600).toEpochMilli())
                .setEndAtMs(NOW.plusSeconds(3600).toEpochMilli())
                .setOrdinaryPriceCent(2990).build());

        assertEquals("S20261212040000000001", reply.getOrderNo());
        assertEquals("created", reply.getStatus());
        assertEquals(1990, reply.getAmountCent());
        assertEquals(1, orders.held(77L));
        assertEquals(1, orders.orderCount());
    }

    @Test
    void theStateReadReturnsTheReservationAsAKindThreeOrder() {
        orders.addAllocation(77L, 501L, 9001L, 3);
        create(request().setPolicyVersion(2).setEventId("evt-1")
                .setActivityId(9001).setAllocationId(77).setPromotionVersion(4)
                .setAcceptedAtMs(NOW.minusSeconds(10).toEpochMilli())
                .setStartAtMs(NOW.minusSeconds(3600).toEpochMilli())
                .setEndAtMs(NOW.plusSeconds(3600).toEpochMilli())
                .setOrdinaryPriceCent(2990).build());

        Order.SeckillOrderStateReply reply = state("S20261212040000000001");

        assertTrue(reply.getExists());
        assertEquals("created", reply.getStatus());
        assertEquals(3, reply.getKind());
        assertEquals("", reply.getClosedReason());
    }

    @Test
    void aReservationCannotBeClosedBeforeTheAuthoritativeFifteenMinutes() {
        orders.addAllocation(77L, 501L, 9001L, 3);
        create(request().setPolicyVersion(2).setEventId("evt-1")
                .setActivityId(9001).setAllocationId(77).setPromotionVersion(4)
                .setAcceptedAtMs(NOW.minusSeconds(10).toEpochMilli())
                .setStartAtMs(NOW.minusSeconds(3600).toEpochMilli())
                .setEndAtMs(NOW.plusSeconds(3600).toEpochMilli())
                .setOrdinaryPriceCent(2990).build());

        Order.ExpireSeckillOrderReply reply = expire("S20261212040000000001");

        assertFalse(reply.getExpired());
        assertEquals("created", reply.getStatus());
        assertEquals(1, orders.held(77L));
    }

    @Test
    void anExpiredReservationReturnsItsUnitExactlyOnce() {
        orders.addAllocation(77L, 501L, 9001L, 3);
        create(request().setPolicyVersion(2).setEventId("evt-1")
                .setActivityId(9001).setAllocationId(77).setPromotionVersion(4)
                .setAcceptedAtMs(NOW.minusSeconds(10).toEpochMilli())
                .setStartAtMs(NOW.minusSeconds(3600).toEpochMilli())
                .setEndAtMs(NOW.plusSeconds(3600).toEpochMilli())
                .setOrdinaryPriceCent(2990).build());
        orders.forceCreatedAt("S20261212040000000001", NOW.minus(Duration.ofMinutes(16)));

        Order.ExpireSeckillOrderReply first = expire("S20261212040000000001");
        Order.ExpireSeckillOrderReply replay = expire("S20261212040000000001");

        assertTrue(first.getExpired());
        assertEquals("closed", first.getStatus());
        assertEquals("timeout", first.getClosedReason());
        assertTrue(replay.getExpired());
        assertEquals(0, orders.held(77L));
        assertEquals(1, orders.returned(77L));
    }

    @Test
    void aLegacyRequestIsNotSilentlyDowngradedToTheReservationCore() {
        RuntimeException failure = grpcFailure(() -> create(request()
                .setPolicyVersion(0).setAllocationId(77).build()));

        assertTrue(Status.fromThrowable(failure).getCode() == Status.Code.INVALID_ARGUMENT,
                failure.getMessage());
        assertEquals(0, orders.orderCount());
    }

    @Test
    void aPolicy2ReservationWithoutABuyerTenantIsRefused() {
        RuntimeException failure = grpcFailure(() -> create(request().setTenantId(0)
                .setPolicyVersion(2).setEventId("evt-1").setActivityId(9001)
                .setAllocationId(77).setPromotionVersion(4)
                .setAcceptedAtMs(NOW.minusSeconds(10).toEpochMilli())
                .setStartAtMs(NOW.minusSeconds(3600).toEpochMilli())
                .setEndAtMs(NOW.plusSeconds(3600).toEpochMilli())
                .setOrdinaryPriceCent(2990).build()));

        assertTrue(Status.fromThrowable(failure).getCode() == Status.Code.INVALID_ARGUMENT,
                failure.getMessage());
        assertEquals(0, orders.orderCount());
    }

    private Order.CreateSeckillOrderReq.Builder request() {
        return Order.CreateSeckillOrderReq.newBuilder()
                .setTenantId(9)
                .setVoucher("S20261212040000000001")
                .setGoodsId(501)
                .setPriceCent(1990)
                .setItemType(1);
    }

    private Order.OrderReply create(Order.CreateSeckillOrderReq request) {
        AtomicReference<Order.OrderReply> value = new AtomicReference<>();
        RuntimeException failure = grpcFailure(() -> service.createSeckillOrder(request,
                observer(value::set, failureRef -> {
                    throw failureRef instanceof RuntimeException runtime
                            ? runtime : Status.fromThrowable(failureRef).asRuntimeException();
                })));
        if (failure != null) {
            throw failure;
        }
        return value.get();
    }

    private Order.SeckillOrderStateReply state(String orderNo) {
        AtomicReference<Order.SeckillOrderStateReply> value = new AtomicReference<>();
        service.getSeckillOrderState(Order.GetSeckillOrderStateReq.newBuilder()
                        .setOrderNo(orderNo).build(),
                observer(value::set, failure -> {
                    throw failure instanceof RuntimeException runtime
                            ? runtime : Status.fromThrowable(failure).asRuntimeException();
                }));
        return value.get();
    }

    private Order.ExpireSeckillOrderReply expire(String orderNo) {
        AtomicReference<Order.ExpireSeckillOrderReply> value = new AtomicReference<>();
        service.expireSeckillOrder(Order.ExpireSeckillOrderReq.newBuilder()
                        .setOrderNo(orderNo).build(),
                observer(value::set, failure -> {
                    throw failure instanceof RuntimeException runtime
                            ? runtime : Status.fromThrowable(failure).asRuntimeException();
                }));
        return value.get();
    }

    private static RuntimeException grpcFailure(Runnable action) {
        try {
            action.run();
            return null;
        } catch (RuntimeException failure) {
            return failure;
        }
    }

    private static <T> StreamObserver<T> observer(java.util.function.Consumer<T> onNext,
            java.util.function.Consumer<Throwable> onError) {
        return new StreamObserver<>() {
            @Override
            public void onNext(T value) {
                onNext.accept(value);
            }

            @Override
            public void onError(Throwable failure) {
                onError.accept(failure);
            }

            @Override
            public void onCompleted() {
            }
        };
    }

    private static final class InMemoryOrders implements SeckillOrderRepository {
        private final List<Allocation> allocations = new ArrayList<>();
        private final List<Created> created = new ArrayList<>();
        private final List<Long> returns = new ArrayList<>();

        void addAllocation(long id, long sku, long activity, long quantity) {
            allocations.add(new Allocation(id, sku, quantity, 0, activity));
        }

        void forceCreatedAt(String reservation, Instant createdAt) {
            Created row = created.stream().filter(c -> c.id().equals(reservation)).findFirst()
                    .orElseThrow();
            created.set(created.indexOf(row), new Created(row.id(), row.allocationId(),
                    row.quantity(), createdAt, "created", ""));
        }

        long held(long allocationId) {
            return allocations.stream().filter(a -> a.allocationId() == allocationId)
                    .mapToLong(Allocation::held).sum();
        }

        long returned(long allocationId) {
            return returns.stream().filter(id -> id == allocationId).count();
        }

        int orderCount() {
            return created.size();
        }

        @Override
        public Optional<Allocation> findAllocation(long allocationId) {
            return allocations.stream().filter(a -> a.allocationId() == allocationId).findFirst();
        }

        @Override
        public Optional<Long> findOrder(String reservationId) {
            return created.stream().filter(c -> c.id().equals(reservationId))
                    .map(c -> (long) (created.indexOf(c) + 1)).findFirst();
        }

        @Override
        public Optional<Long> allocationOf(String reservationId) {
            return created.stream().filter(c -> c.id().equals(reservationId))
                    .map(Created::allocationId).findFirst();
        }

        @Override
        public long quantityOf(String reservationId) {
            return created.stream().filter(c -> c.id().equals(reservationId))
                    .mapToLong(Created::quantity).findFirst().orElse(0);
        }

        @Override
        public long reserveAndInsert(String reservationId, long allocationId, long quantity,
                long seckillPriceCents, long ordinaryPriceCents, long promotionVersion,
                long acceptedAtMillis) {
            Allocation allocation = findAllocation(allocationId).orElseThrow();
            allocations.set(allocations.indexOf(allocation), new Allocation(allocation.allocationId(),
                    allocation.skuId(), allocation.quantity(), allocation.held() + quantity,
                    allocation.activityId()));
            created.add(new Created(reservationId, allocationId, quantity, Instant.now(),
                    "created", ""));
            return created.size();
        }

        @Override
        public boolean markReleased(String reservationId, long allocationId, long quantity) {
            Created row = created.stream().filter(c -> c.id().equals(reservationId)).findFirst()
                    .orElseThrow();
            if ("closed".equals(row.status())) {
                return false;
            }
            allocations.set(allocations.indexOf(findAllocation(allocationId).orElseThrow()),
                    new Allocation(allocationId, row.allocationId(), 3, 0, 9001));
            returns.add(allocationId);
            created.set(created.indexOf(row), new Created(row.id(), row.allocationId(),
                    row.quantity(), row.createdAt(), "closed", "timeout"));
            return true;
        }

        @Override
        public boolean isReleased(String reservationId) {
            return created.stream().anyMatch(c -> c.id().equals(reservationId)
                    && "closed".equals(c.status()));
        }

        @Override
        public long returnRemainder(long allocationId) {
            return 0;
        }

        @Override
        public Optional<SeckillOrderState> findState(String reservationId) {
            return created.stream().filter(c -> c.id().equals(reservationId))
                    .map(c -> new SeckillOrderState(c.id(), c.status(), c.reason(), c.createdAt(), 3))
                    .findFirst();
        }

        @Override
        public boolean expireIfDue(String reservationId, Duration timeout) {
            Created row = created.stream().filter(c -> c.id().equals(reservationId)).findFirst()
                    .orElseThrow();
            if ("closed".equals(row.status())) {
                return true;
            }
            if (Instant.now().isBefore(row.createdAt().plus(timeout))) {
                return false;
            }
            return markReleased(reservationId, row.allocationId(), row.quantity());
        }

        private record Created(String id, long allocationId, long quantity, Instant createdAt,
                String status, String reason) {
        }
    }
}
