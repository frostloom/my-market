package com.frostloom.market.trade.seckill;

import io.grpc.Status;
import io.grpc.stub.StreamObserver;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import mall.v1.Order;
import mall.v1.OrderServiceGrpc;

/**
 * The three Go-facing seckill authority RPCs.
 *
 * <p>The Java reservation core only accepts a complete policy2 acceptance
 * snapshot. Legacy policy0/1 stays on its frozen Go authority until an explicit
 * migration phase; accepting it here would silently claim a different order
 * lifecycle.
 */
public final class TradeSeckillGrpcService extends OrderServiceGrpc.OrderServiceImplBase {

    static final Duration LEGACY_ORDER_TIMEOUT = Duration.ofMinutes(15);

    private final SeckillOrderConsumer consumer;
    private final SeckillOrderRepository orders;
    private final Clock clock;

    public TradeSeckillGrpcService(SeckillOrderConsumer consumer,
            SeckillOrderRepository orders, Clock clock) {
        this.consumer = consumer;
        this.orders = orders;
        this.clock = clock;
    }

    @Override
    public void createSeckillOrder(Order.CreateSeckillOrderReq request,
            StreamObserver<Order.OrderReply> response) {
        String invalid = invalidManagedRequest(request);
        if (invalid != null) {
            response.onError(Status.INVALID_ARGUMENT.withDescription(invalid).asRuntimeException());
            return;
        }
        try {
            SeckillReservationSnapshot snapshot = new SeckillReservationSnapshot(
                    request.getActivityId(), request.getGoodsId(), request.getPriceCent(),
                    request.getOrdinaryPriceCent(), request.getFaceValueCent(),
                    request.getBonusCent(), request.getItemType(), 1, request.getStartAtMs(),
                    request.getEndAtMs(), request.getAcceptedAtMs(),
                    request.getPromotionVersion());
            SeckillReservationCommand command = new SeckillReservationCommand(
                    request.getVoucher(), request.getAllocationId(), snapshot);
            consumer.createOrder(command);
            response.onNext(Order.OrderReply.newBuilder()
                    .setOrderNo(request.getVoucher())
                    .setStatus("created")
                    .setAmountCent(request.getPriceCent())
                    .setCreatedAt(clock.instant().toString())
                    .build());
            response.onCompleted();
        } catch (RuntimeException refusal) {
            response.onError(Status.FAILED_PRECONDITION
                    .withDescription(refusal.getMessage()).withCause(refusal).asRuntimeException());
        }
    }

    @Override
    public void getSeckillOrderState(Order.GetSeckillOrderStateReq request,
            StreamObserver<Order.SeckillOrderStateReply> response) {
        try {
            SeckillOrderState state = orders.findState(request.getOrderNo()).orElse(null);
            response.onNext(state == null
                    ? Order.SeckillOrderStateReply.newBuilder().setExists(false).build()
                    : Order.SeckillOrderStateReply.newBuilder()
                            .setExists(true).setStatus(state.status())
                            .setClosedReason(state.closedReason()).setKind(state.kind()).build());
            response.onCompleted();
        } catch (RuntimeException failure) {
            response.onError(Status.INTERNAL.withCause(failure).asRuntimeException());
        }
    }

    @Override
    public void expireSeckillOrder(Order.ExpireSeckillOrderReq request,
            StreamObserver<Order.ExpireSeckillOrderReply> response) {
        try {
            boolean expired = orders.expireIfDue(request.getOrderNo(), LEGACY_ORDER_TIMEOUT);
            SeckillOrderState state = orders.findState(request.getOrderNo()).orElse(null);
            response.onNext(Order.ExpireSeckillOrderReply.newBuilder()
                    .setExpired(expired)
                    .setStatus(state == null ? "" : state.status())
                    .setClosedReason(state == null ? "" : state.closedReason())
                    .build());
            response.onCompleted();
        } catch (RuntimeException failure) {
            response.onError(Status.INTERNAL.withCause(failure).asRuntimeException());
        }
    }

    private static String invalidManagedRequest(Order.CreateSeckillOrderReq request) {
        if (request.getPolicyVersion() != 2) {
            return "policy_version must be 2 for the Java seckill authority";
        }
        if (request.getEventId().isBlank() || request.getActivityId() <= 0
                || request.getAllocationId() <= 0 || request.getPromotionVersion() <= 0) {
            return "complete policy2 identity and allocation are required";
        }
        if (request.getVoucher().isBlank() || request.getGoodsId() <= 0
                || request.getPriceCent() < 0 || request.getOrdinaryPriceCent() < 0) {
            return "voucher, goods and non-negative prices are required";
        }
        if (request.getStartAtMs() < 0 || request.getEndAtMs() <= request.getStartAtMs()
                || request.getAcceptedAtMs() < request.getStartAtMs()
                || request.getAcceptedAtMs() >= request.getEndAtMs()) {
            return "accepted_at_ms must lie inside the frozen window";
        }
        if (request.getItemType() != 1 && request.getItemType() != 2) {
            return "item_type must be general (1) or credit (2)";
        }
        if (request.getItemType() == 1
                && (request.getFaceValueCent() != 0 || request.getBonusCent() != 0)) {
            return "general items have no credit face or bonus";
        }
        if (request.getItemType() == 2 && request.getFaceValueCent() <= 0) {
            return "credit items require a positive face value";
        }
        return null;
    }
}
