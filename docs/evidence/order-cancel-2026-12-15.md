# Buyer cancellation of unpaid orders: 2026-12-15

This records the ordinary-flow buyer cancellation endpoint, matching the
legacy Go BFF `POST /api/v1/orders/{no}/cancel` behaviour on the Java trade
service.

## Behavior

`POST /api/orders/{orderId}/cancel` cancels the verified buyer's own unpaid
order:

- the checkout moves to `CLOSED`, stock holds return to `ordinary_available`
  and locked coupons are released in one transaction;
- a repeated cancel of a closed order is a no-op;
- another buyer's order is refused with `FORBIDDEN_CHECKOUT` (403);
- a paid or otherwise non-payable order is refused with `ILLEGAL_STATE` (409);
- a missing order is refused with `NOT_FOUND` (404);
- a provider success callback that arrives after the close settles the attempt
  and enqueues `refundRequired` instead of reviving or fulfilling the order.

## Verification

Targeted tests:

```text
./gradlew :services:commerce:trade-service:test \
  --tests 'com.frostloom.market.trade.payment.PaymentDeadlineTest' \
  --tests 'com.frostloom.market.trade.web.OrderCancelControllerTest' \
  --tests 'com.frostloom.market.trade.web.OrderControllerTest'
BUILD SUCCESSFUL
```

The full Trade regression then passed:

```text
./gradlew :services:commerce:trade-service:test
BUILD SUCCESSFUL in 3m 20s
```

## Limits

- Cancellation does not call the payment provider to void an already-created
  provider payment; a late success is handled by the existing closed-checkout
  refund-required path.
- The endpoint is covered by unit/persistence tests; it has not been re-run
  against a live Compose stack in this change.
