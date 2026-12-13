package com.frostloom.market.trade.seckill;

import io.grpc.Status;
import io.grpc.stub.StreamObserver;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import mall.v1.Order;
import mall.v1.OrderServiceGrpc;

/**
 * The Go-facing seckill order and payment authority RPCs.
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
    private final SeckillPaymentService payments;
    private final Clock clock;

    public TradeSeckillGrpcService(SeckillOrderConsumer consumer,
            SeckillOrderRepository orders, Clock clock) {
        this(consumer, orders, null, clock);
    }

    public TradeSeckillGrpcService(SeckillOrderConsumer consumer,
            SeckillOrderRepository orders, SeckillPaymentService payments, Clock clock) {
        this.consumer = consumer;
        this.orders = orders;
        this.payments = payments;
        this.clock = clock;
    }

    @Override
    public void beginPayment(Order.BeginPaymentReq request,
            StreamObserver<Order.BeginPaymentReply> response) {
        if (payments == null) {
            response.onError(Status.UNAVAILABLE
                    .withDescription("seckill payment state is not configured").asRuntimeException());
            return;
        }
        if (request.getTenantId() <= 0 || request.getOrderNo().isBlank()
                || request.getAmountCent() <= 0 || request.getProvider().isBlank()) {
            response.onError(Status.INVALID_ARGUMENT
                    .withDescription("tenant, order, positive amount and provider are required")
                    .asRuntimeException());
            return;
        }
        try {
            SeckillPaymentStart start = payments.beginPayment(request.getOrderNo(),
                    request.getTenantId(), request.getProvider(), request.getAmountCent());
            response.onNext(Order.BeginPaymentReply.newBuilder()
                    .setTradeNo(start.tradeNo())
                    .setReused(start.reused())
                    .build());
            response.onCompleted();
        } catch (RuntimeException failure) {
            response.onError(paymentFailure(failure));
        }
    }

    @Override
    public void markPaid(Order.MarkPaidReq request,
            StreamObserver<Order.OrderReply> response) {
        if (payments == null) {
            response.onError(Status.UNAVAILABLE
                    .withDescription("seckill payment state is not configured").asRuntimeException());
            return;
        }
        if (request.getTenantId() <= 0 || request.getOrderNo().isBlank()
                || request.getProvider().isBlank()
                || request.getProviderTradeNo().isBlank()
                || request.getAmountCent() <= 0) {
            response.onError(Status.INVALID_ARGUMENT
                    .withDescription("complete provider callback identity is required")
                    .asRuntimeException());
            return;
        }
        try {
            SeckillPaymentResult result = payments.handleCallback(request.getTenantId(),
                    request.getOrderNo(),
                    request.getProvider(), request.getProviderTradeNo(),
                    request.getAmountCent(), request.getPaid(), request.getSignatureVerified());
            SeckillPaymentOrder order = payments.findOrder(request.getOrderNo())
                    .orElseThrow(() -> new IllegalStateException("the paid order disappeared"));
            response.onNext(orderReply(order, result.compensationStatus()));
            response.onCompleted();
        } catch (RuntimeException failure) {
            response.onError(paymentFailure(failure));
        }
    }

    @Override
    public void cancelOrder(Order.CancelOrderReq request,
            StreamObserver<Order.OrderReply> response) {
        if (payments == null) {
            response.onError(Status.UNAVAILABLE
                    .withDescription("seckill payment state is not configured").asRuntimeException());
            return;
        }
        if (request.getTenantId() <= 0 || request.getOrderNo().isBlank()) {
            response.onError(Status.INVALID_ARGUMENT
                    .withDescription("tenant and order number are required").asRuntimeException());
            return;
        }
        try {
            SeckillPaymentOrder before = payments.findOrder(request.getOrderNo())
                    .filter(found -> found.tenantId() == request.getTenantId())
                    .orElse(null);
            if (before == null) {
                response.onError(Status.NOT_FOUND.withDescription("seckill order not found")
                        .asRuntimeException());
                return;
            }
            if ("PAID".equals(before.status())) {
                response.onError(Status.FAILED_PRECONDITION
                        .withDescription("a paid seckill order cannot be cancelled")
                        .asRuntimeException());
                return;
            }
            if ("PENDING_PAYMENT".equals(before.status())) {
                consumer.release(request.getOrderNo(), "ACTIVE_CAMPAIGN");
            }
            SeckillPaymentOrder cancelled = payments.findOrder(request.getOrderNo())
                    .orElseThrow(() -> new IllegalStateException("the cancelled order disappeared"));
            if ("PAID".equals(cancelled.status())) {
                response.onError(Status.FAILED_PRECONDITION
                        .withDescription("the order became paid before cancellation")
                        .asRuntimeException());
                return;
            }
            response.onNext(orderReply(cancelled, ""));
            response.onCompleted();
        } catch (RuntimeException failure) {
            response.onError(paymentFailure(failure));
        }
    }

    @Override
    public void refundOrder(Order.RefundOrderReq request,
            StreamObserver<Order.RefundReply> response) {
        if (payments == null) {
            response.onError(Status.UNAVAILABLE
                    .withDescription("seckill payment state is not configured").asRuntimeException());
            return;
        }
        if (request.getTenantId() <= 0 || request.getOrderNo().isBlank()) {
            response.onError(Status.INVALID_ARGUMENT
                    .withDescription("tenant and order number are required").asRuntimeException());
            return;
        }
        try {
            SeckillPaymentOrder order = payments.findOrder(request.getOrderNo())
                    .filter(found -> found.tenantId() == request.getTenantId())
                    .orElse(null);
            if (order == null) {
                response.onError(Status.NOT_FOUND.withDescription("seckill order not found")
                        .asRuntimeException());
                return;
            }
            SeckillRefundResult refund = payments.refund(request.getOrderNo(),
                    request.getTenantId());
            response.onNext(Order.RefundReply.newBuilder()
                    .setStatus(refund.status())
                    .setRefundCent(refund.refundCents())
                    .build());
            response.onCompleted();
        } catch (RuntimeException failure) {
            response.onError(paymentFailure(failure));
        }
    }

    @Override
    public void getOrder(Order.GetOrderReq request,
            StreamObserver<Order.OrderReply> response) {
        if (payments == null) {
            response.onError(Status.UNAVAILABLE
                    .withDescription("seckill payment state is not configured").asRuntimeException());
            return;
        }
        if (request.getTenantId() <= 0 || request.getOrderNo().isBlank()) {
            response.onError(Status.INVALID_ARGUMENT
                    .withDescription("tenant and order number are required").asRuntimeException());
            return;
        }
        try {
            SeckillPaymentOrder order = payments.findOrder(request.getOrderNo())
                    .filter(found -> found.tenantId() == request.getTenantId())
                    .orElse(null);
            if (order == null) {
                response.onError(Status.NOT_FOUND.withDescription("seckill order not found")
                        .asRuntimeException());
                return;
            }
            response.onNext(orderReply(order, ""));
            response.onCompleted();
        } catch (RuntimeException failure) {
            response.onError(paymentFailure(failure));
        }
    }

    @Override
    public void listOrders(Order.ListOrdersReq request,
            StreamObserver<Order.ListOrdersReply> response) {
        if (payments == null) {
            response.onError(Status.UNAVAILABLE
                    .withDescription("seckill payment state is not configured").asRuntimeException());
            return;
        }
        if (request.getTenantId() <= 0) {
            response.onError(Status.INVALID_ARGUMENT
                    .withDescription("tenant is required").asRuntimeException());
            return;
        }
        try {
            SeckillOrderPage page = payments.listOrders(request.getTenantId(),
                    request.getPage().getCursor(), request.getPage().getPageSize());
            Order.ListOrdersReply.Builder reply = Order.ListOrdersReply.newBuilder()
                    .setNextCursor(page.nextCursor())
                    .setHasMore(page.hasMore());
            for (SeckillPaymentOrder order : page.items()) {
                reply.addItems(orderReply(order, ""));
            }
            response.onNext(reply.build());
            response.onCompleted();
        } catch (RuntimeException failure) {
            response.onError(paymentFailure(failure));
        }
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
                    request.getVoucher(), request.getTenantId(), request.getAllocationId(), snapshot);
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
        if (request.getTenantId() <= 0 || request.getEventId().isBlank() || request.getActivityId() <= 0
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

    private static Order.OrderReply orderReply(SeckillPaymentOrder order,
            String compensationStatus) {
        Order.OrderItem item = Order.OrderItem.newBuilder()
                .setGoodsId(order.skuId())
                .setGoodsType(order.itemType())
                .setPriceCent(order.unitPriceCents())
                .setQty(Math.toIntExact(order.quantity()))
                .build();
        Order.OrderReply.Builder reply = Order.OrderReply.newBuilder()
                .setOrderNo(order.reservationId())
                .setStatus("PAID".equals(order.status())
                        && ("SHIPPED".equals(order.fulfillmentState())
                                || "DELIVERED".equals(order.fulfillmentState()))
                        ? "fulfilled" : switch (order.status()) {
                    case "PAID" -> "paid";
                    case "CLOSED" -> "closed";
                    case "REFUNDING" -> "refunding";
                    case "REFUNDED" -> "refunded";
                    default -> "created";
                })
                .setAmountCent(order.payableCents())
                .addItems(item)
                .setCreatedAt(order.createdAt().toString())
                .setCursor(order.cursor());
        if (order.paidAt() != null) {
            reply.setPaidAt(order.paidAt().toString());
        }
        if (order.fulfilledAt() != null && (("SHIPPED".equals(order.fulfillmentState()))
                || "DELIVERED".equals(order.fulfillmentState()))) {
            reply.setFulfilledAt(order.fulfilledAt().toString());
        }
        if (!order.closedReason().isBlank()) {
            reply.setClosedReason(order.closedReason());
        }
        if (!compensationStatus.isBlank()) {
            reply.setCompensationStatus(compensationStatus);
        }
        return reply.build();
    }

    private static RuntimeException paymentFailure(RuntimeException failure) {
        Status status = failure instanceof IllegalArgumentException
                ? Status.INVALID_ARGUMENT : Status.FAILED_PRECONDITION;
        return status.withDescription(failure.getMessage()).withCause(failure).asRuntimeException();
    }
}
