# Signed HTTP carrier channel: 2026-12-14

This records the provider-neutral shipping layer added after the refund
channel. It gives physical fulfilment an explicit outbound integration seam
without claiming that a real carrier or parcel movement exists.

## Behavior

`COMMERCE_SHIPPING_CHANNEL` selects the `PhysicalShipPort` implementation:

| Value | Behavior |
|---|---|
| unset / `none` | every physical shipment is refused before submission and the task stays `READY` |
| `mock` | process-local idempotent carrier used only for local verification |
| `http` | signed HTTP carrier enabled only with an endpoint and secret |
| unknown | no carrier bean; service startup fails closed |

The `http` channel sends exact JSON with a stable `Idempotency-Key` and
HMAC-SHA256 `X-Shipment-Signature`. Only a 2xx `ACCEPTED` response with a
non-empty `trackingRef` returns a waybill. A 4xx is an explicit refusal and
leaves the task `READY`. Transport failures, 5xx, malformed success bodies and
accepted responses without a tracking reference have unknown outcomes; the
worker retries with the same shipment reference.

## Verification

Targeted adapter and configuration tests:

```text
./gradlew :services:commerce:trade-service:test \
  --tests 'com.frostloom.market.trade.fulfillment.HttpPhysicalShipPortTest' \
  --tests 'com.frostloom.market.trade.PhysicalShippingConfigurationTest' \
  --tests 'com.frostloom.market.trade.fulfillment.FulfillmentRecoveryTest'
BUILD SUCCESSFUL
```

The loopback HTTP tests assert the exact body, stable idempotency key,
HMAC-SHA256 signature, accepted tracking reference, explicit refusal and
unknown outcomes. The full Trade regression then passed:

```text
./gradlew :services:commerce:trade-service:test
BUILD SUCCESSFUL in 3m 36s
```

Compose configuration is pinned by:

```text
go test ./deploy/compose \
  -run TestTradeShippingCarrierDefaultsOffAndHasAnExplicitHTTPConfiguration \
  -count=1
ok github.com/frostloom/my-market/deploy/compose
```

## Limits

- `mock` proves the Worker integration and idempotency, not physical shipping.
- The default remains `none`; production must select and configure a real
  carrier before physical fulfilment executes.
- A real provider needs its request/response mapping and credentials. The
  provider-neutral contract applies when that provider implements the small
  signed JSON contract.
- Kubernetes egress remains default-deny. The deployment must add a route for
  the selected carrier endpoint before using this adapter outside Compose.
