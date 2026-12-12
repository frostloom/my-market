package com.frostloom.market.trade.seckill;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import io.grpc.ManagedChannel;
import io.grpc.ManagedChannelBuilder;
import io.grpc.Metadata;
import io.grpc.Status;
import io.grpc.StatusRuntimeException;
import io.grpc.stub.MetadataUtils;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.List;
import java.util.Optional;
import mall.v1.Order;
import mall.v1.OrderServiceGrpc;
import org.junit.jupiter.api.Test;

/**
 * The Go consumer reaches Trade over real gRPC, not an in-process shortcut.
 */
class TradeSeckillGrpcTransportTest {

    private static final Instant NOW = Instant.parse("2026-12-12T04:00:00Z");
    private static final String TOKEN = "private-control-token";

    @Test
    void aCallerWithoutTheControlTokenIsRefused() {
        InMemoryOrders orders = new InMemoryOrders();
        orders.addAllocation(77L, 501L, 9001L, 3);
        TradeSeckillGrpcService service = new TradeSeckillGrpcService(
                new SeckillOrderConsumer(orders), orders, Clock.fixed(NOW, ZoneOffset.UTC));
        try (TradeSeckillGrpcServer server = TradeSeckillGrpcServer.start(0, service, TOKEN)) {
            ManagedChannel channel = ManagedChannelBuilder
                    .forAddress("127.0.0.1", server.port()).usePlaintext().build();
            try {
            OrderServiceGrpc.OrderServiceBlockingStub client =
                    OrderServiceGrpc.newBlockingStub(channel);

            StatusRuntimeException refusal = assertThrows(StatusRuntimeException.class,
                    () -> client.getSeckillOrderState(stateRequest()));

            assertEquals(Status.Code.UNAUTHENTICATED, refusal.getStatus().getCode());
            } finally {
                channel.shutdownNow();
            }
        } finally {
            orders.cleanup();
        }
    }

    @Test
    void theExactControlTokenCreatesAndReadsTheOrder() {
        InMemoryOrders orders = new InMemoryOrders();
        orders.addAllocation(77L, 501L, 9001L, 3);
        TradeSeckillGrpcService service = new TradeSeckillGrpcService(
                new SeckillOrderConsumer(orders), orders, Clock.fixed(NOW, ZoneOffset.UTC));
        try (TradeSeckillGrpcServer server = TradeSeckillGrpcServer.start(0, service, TOKEN)) {
            ManagedChannel channel = ManagedChannelBuilder
                    .forAddress("127.0.0.1", server.port()).usePlaintext().build();
            try {
            Metadata headers = new Metadata();
            headers.put(SeckillControlTokenInterceptor.TOKEN, TOKEN);
            OrderServiceGrpc.OrderServiceBlockingStub client =
                    OrderServiceGrpc.newBlockingStub(channel).withInterceptors(
                            MetadataUtils.newAttachHeadersInterceptor(headers));

            Order.OrderReply created = client.createSeckillOrder(managedRequest());
            Order.SeckillOrderStateReply state = client.getSeckillOrderState(stateRequest());

            assertEquals("S20261212040000000001", created.getOrderNo());
            assertEquals("created", state.getStatus());
            assertEquals(3, state.getKind());
            } finally {
                channel.shutdownNow();
            }
        } finally {
            orders.cleanup();
        }
    }

    private static Order.CreateSeckillOrderReq managedRequest() {
        return Order.CreateSeckillOrderReq.newBuilder()
                .setTenantId(9)
                .setVoucher("S20261212040000000001")
                .setGoodsId(501)
                .setPriceCent(1990)
                .setItemType(1)
                .setPolicyVersion(2)
                .setEventId("evt-1")
                .setActivityId(9001)
                .setAllocationId(77)
                .setPromotionVersion(4)
                .setAcceptedAtMs(NOW.minusSeconds(10).toEpochMilli())
                .setStartAtMs(NOW.minusSeconds(3600).toEpochMilli())
                .setEndAtMs(NOW.plusSeconds(3600).toEpochMilli())
                .setOrdinaryPriceCent(2990)
                .build();
    }

    private static Order.GetSeckillOrderStateReq stateRequest() {
        return Order.GetSeckillOrderStateReq.newBuilder()
                .setOrderNo("S20261212040000000001").build();
    }

    private static final class InMemoryOrders implements SeckillOrderRepository {
        private final List<Allocation> allocations = new ArrayList<>();
        private final List<Created> created = new ArrayList<>();

        void addAllocation(long id, long sku, long activity, long quantity) {
            allocations.add(new Allocation(id, sku, quantity, 0, activity));
        }

        void cleanup() {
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
        public long reserveAndInsert(String reservationId, long allocationId, long quantity,
                long seckillPriceCents, long ordinaryPriceCents, long promotionVersion,
                long acceptedAtMillis) {
            Allocation allocation = findAllocation(allocationId).orElseThrow();
            allocations.set(allocations.indexOf(allocation), new Allocation(
                    allocation.allocationId(), allocation.skuId(), allocation.quantity(),
                    allocation.held() + quantity, allocation.activityId()));
            created.add(new Created(reservationId, Instant.now()));
            return created.size();
        }

        @Override
        public Optional<SeckillOrderState> findState(String reservationId) {
            return created.stream().filter(c -> c.id().equals(reservationId))
                    .map(c -> new SeckillOrderState(c.id(), "created", "", c.createdAt(), 3))
                    .findFirst();
        }

        @Override
        public Optional<Long> allocationOf(String reservationId) {
            return Optional.empty();
        }

        @Override
        public long quantityOf(String reservationId) {
            return 0;
        }

        @Override
        public boolean markReleased(String reservationId, long allocationId, long quantity) {
            return false;
        }

        @Override
        public boolean isReleased(String reservationId) {
            return false;
        }

        @Override
        public long returnRemainder(long allocationId) {
            return 0;
        }

        @Override
        public boolean expireIfDue(String reservationId, Duration timeout) {
            return false;
        }

        private record Created(String id, Instant createdAt) {
        }
    }
}
