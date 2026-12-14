# Refund channel selection: 2026-12-14

This records the explicit refund-channel layer added before any real provider
integration.

## Behavior

`COMMERCE_REFUND_CHANNEL` selects the `RefundChannel` implementation:

| Value | Behavior |
|---|---|
| unset / `none` | every refund is refused; approved requests remain visible as `REFUNDING` |
| `mock` | local idempotent channel used only for full HTTP verification |
| `http` | provider-neutral signed HTTP adapter, enabled only with endpoint and secret |
| unknown | no channel bean; service startup fails closed |

The mock channel keys by the request's stable `refundRef` and returns the first
amount on replay. Reusing the same reference with a different amount is refused.
It does not write a real-money ledger.

The `http` adapter sends exact JSON with a stable `Idempotency-Key` and
HMAC-SHA256 `X-Refund-Signature`. Only a 2xx `SUCCEEDED` response with a
positive amount no greater than the request is accepted. Explicit 4xx responses
refuse; transport failures, 5xx and malformed success bodies are unknown
outcomes.

## Verification

Targeted test:

```text
./gradlew :services:commerce:trade-service:test \
  --tests 'com.frostloom.market.trade.aftersale.RefundChannelConfigurationTest'
PASS
```

The signed HTTP adapter additionally passes:

```text
./gradlew :services:commerce:trade-service:test \
  --tests 'com.frostloom.market.trade.aftersale.HttpRefundChannelTest'
PASS
```

These tests use a real loopback HTTP server and assert:

- exact request JSON and idempotency key;
- HMAC-SHA256 of the exact body;
- 2xx success parsing;
- 4xx refusal classification;
- 5xx and malformed JSON remain unknown outcomes.

Full HTTP parity with the trade service explicitly configured as
`COMMERCE_REFUND_CHANNEL=mock`:

```text
PASS TestCommerceParity 6.73s
PASS javaRechargeCreditsAiBalance 1.47s
PASS javaMonthlyCardActivatesBillingSubscription 4.81s
PASS javaOrdinaryPurchaseReplacesGoWritePath 0.33s
PASS seckillReservationIsStillServedByGo 0.12s
SKIP legacyRechargeStillWorks (pre-cutover baseline)
```

Full Java Trade regression:

```text
./gradlew :services:commerce:trade-service:test
BUILD SUCCESSFUL in 3m 12s
```

The AI-credit path completed:

```text
buyer after-sale request -> REQUESTED
merchant approval        -> REFUNDING
operator execution       -> mock channel + Billing reversal
after-sale request       -> SUCCEEDED
```

## Limits

- `mock` proves orchestration, idempotency and state transitions, not real fund
  movement.
- The default remains `none`; production must supply a real provider adapter
  and credentials before enabling refund execution.
- The generic `http` adapter still needs provider-specific request/response
  mapping if the selected provider does not implement this exact small contract.
