# Payment channel selection: 2026-12-15

This records the explicit outbound payment channel added to the ordinary
commerce flow, mirroring the refund and shipping channels.

## Behavior

`COMMERCE_PAYMENT_CHANNEL` selects the `PaymentChannel` implementation:

| Value | Behavior |
|---|---|
| unset / `none` | callback-only settlement; no outbound provider request, begin returns only the attempt fields |
| `mock` | process-local idempotent channel used only for local verification; returns mock provider, trade and pay URL |
| `http` | provider-neutral signed HTTP creation adapter, enabled only with endpoint and secret |
| unknown | no channel bean; service startup fails closed |

The channel is called after `BeginPayment` allocates the attempt. The reference
is stable (`payment:<tradeId>`), a replay reuses the stored attempt amount and
the provider is expected to converge on the first payment. An attempt that is
already terminal is not sent to the channel again.

The `http` adapter sends exact JSON
`{"tradeId":…,"amountCents":…,"paymentRef":"payment:<tradeId>"}` with
`Idempotency-Key: <paymentRef>` and HMAC-SHA256 `X-Payment-Signature`. A 2xx
response must contain
`{"status":"PENDING","provider":"…","providerTradeNo":"…","payUrl":"https://…"}`.
A 4xx is an explicit provider refusal (HTTP 409 at the API); timeouts, 5xx and
malformed responses are unknown outcomes (HTTP 502 at the API). Settlement still
arrives only through the HMAC-signed payment callback; a successful begin never
marks an order paid.

## Verification

Targeted adapter and configuration tests:

```text
./gradlew :services:commerce:trade-service:test \
  --tests 'com.frostloom.market.trade.payment.HttpPaymentChannelTest' \
  --tests 'com.frostloom.market.trade.PaymentChannelConfigurationTest' \
  --tests 'com.frostloom.market.trade.payment.PaymentDeadlineTest' \
  --tests 'com.frostloom.market.trade.web.OrderControllerTest' \
  --tests 'com.frostloom.market.trade.web.PaymentControllerCallbackTest'
BUILD SUCCESSFUL
```

The loopback HTTP tests assert the exact body, stable idempotency key,
HMAC-SHA256 signature, pending instruction parsing, explicit refusal and unknown
outcomes. Compose configuration is pinned by:

```text
go test ./deploy/compose \
  -run TestTradePaymentChannelDefaultsToCallbackOnlyAndHasExplicitHTTPConfiguration \
  -count=1
ok github.com/frostloom/my-market/deploy/compose
```

The full Trade regression then passed:

```text
./gradlew :services:commerce:trade-service:test
BUILD SUCCESSFUL
```

## Limits

- `none` keeps the existing callback-only settlement path; `mock` proves the
  channel seam and idempotency, not money movement.
- A real provider needs its own request/response mapping and credentials. The
  provider-neutral contract applies when that provider implements the small
  signed JSON contract and sends the existing signed callback on payment.
- Payment attempt states do not yet persist the provider instruction; a buyer
  replays begin under the same operation id to recover it.
- The deployment must provide a provider-specific network route before the
  default-deny egress policy can reach an external endpoint.
