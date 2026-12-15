# Compose full-chain E2E rerun: 2026-12-15

This run repeats the Compose full-chain E2E against the checked-out `main`
after Java became the default ordinary-commerce entry, then adds live coverage
for the chat commerce tool loop and the explicit mock payment/shipping channels.

## Environment

- Compose project: `my-market-main` on a local Docker Desktop host.
- Stack: MySQL, Redis, Kafka, Keycloak, Billing, Router, Agent, Gateway,
  mock-provider, commerce-edge, trade-service, ClickHouse, Connect, behavior
  connectors, mall-goods, mall-order, mall-seckill, mall-bff and the local
  RocketMQ profile.
- `mall-bff` runs with `COMMERCE_ENTRY=java` and the rebuilt local image.
- `trade-service` runs with `COMMERCE_REFUND_CHANNEL=mock`,
  `COMMERCE_PAYMENT_CHANNEL=mock` and `COMMERCE_SHIPPING_CHANNEL=mock` for the
  final pass.
- Before the run, the fresh Compose MySQL received `docs/spec/db-schema.sql`,
  `scripts/seed-plans.sql` and `scripts/seed-goods.sql`; the local Keycloak
  `commerce-edge-service` client secret was aligned with
  `MARKET_SERVICE_CLIENT_SECRET` through the Admin API. Secrets stay in
  `deploy/compose/.env` and are not committed.

## Commands and results

### Parity against the Java default entry

```bash
MARKET_E2E_BASE_URL=http://127.0.0.1:18090 \
MARKET_E2E_JAVA_BASE_URL=http://127.0.0.1:18092 \
MARKET_E2E_MYSQL_DSN='root:...@tcp(127.0.0.1:3307)/commerce?parseTime=true' \
MARKET_E2E_BILLING_MYSQL_DSN='root:...@tcp(127.0.0.1:3307)/ai_gateway?parseTime=true' \
MARKET_E2E_CALLBACK_SECRET=... \
MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD=... \
MARKET_E2E_REFUND_EXECUTION=1 \
go test ./tests/e2e -run '^TestCommerceParity$' -count=1 -v
```

```text
PASS TestCommerceParity 11.27s
  PASS javaRechargeCreditsAiBalance                5.60s
  PASS javaMonthlyCardActivatesBillingSubscription 4.36s
  PASS javaOrdinaryPurchaseReplacesGoWritePath     1.23s
  PASS seckillReservationIsStillServedByGo         0.09s
  SKIP legacyRechargeStillWorks (pre-cutover baseline)
```

The run exercised Java catalogue, cart, checkout, CREDIT topup, subscription
activation, after-sale approval/refund with the mock refund channel, and the Go
seckill listing. The Go BFF refused `/api/v1/goods` with `503` as expected.

### Java commerce API

```bash
MARKET_E2E_BASE_URL=http://127.0.0.1:18092 \
MARKET_E2E_TOKEN=<temporary Keycloak buyer JWT> \
MARKET_E2E_MYSQL_DSN='root:...@tcp(127.0.0.1:3307)/commerce?parseTime=true' \
MARKET_E2E_CALLBACK_SECRET=... \
go test -tags e2e_commerce ./tests/e2e -run '^TestCommerceApi$' -count=1 -v
```

```text
PASS TestCommerceApi 0.15s
```

### Async outbox and AI fulfilment

RocketMQ profile started so Trade's `FULFILLMENT_DUE` outbox rows were delivered
and marked `SENT`; the async tests ran against the Java trade service:

```bash
MARKET_E2E_BASE_URL=http://127.0.0.1:18092 \
MARKET_E2E_TOKEN=<temporary Keycloak buyer JWT> \
MARKET_E2E_SUBJECT=<buyer subject> \
MARKET_E2E_AI_FULFILLMENT=1 \
MARKET_E2E_MYSQL_DSN='root:...@tcp(127.0.0.1:3307)/commerce?parseTime=true' \
MARKET_E2E_BILLING_MYSQL_DSN='root:...@tcp(127.0.0.1:3307)/ai_gateway?parseTime=true' \
MARKET_E2E_CALLBACK_SECRET=... \
go test -tags e2e_commerce_async ./tests/e2e \
  -run 'TestCommerceAsyncPipeline|TestCommerceAsyncGrantsAnAiCredit' -count=1 -v
```

```text
PASS TestCommerceAsyncGrantsAnAiCredit 1.41s
PASS TestCommerceAsyncPipeline          2.38s
```

### AI commerce tools and chat loop

`TestAgentCommerceToolsDriveTrade` drove Preview→Confirm cart add and after-sale
filing through the real trade service with a real Keycloak buyer token:

```text
PASS TestAgentCommerceToolsDriveTrade 0.12s
  read order 70 (status PAID) and its after-sale state PAID
  filed after-sale request 5 against line 68
```

For the chat transport, a deterministic local OpenAI-compatible endpoint
returned one `get_coupons` tool call and then a reply containing the tool
result. The live request went through
`POST http://127.0.0.1:18080/portal/chat` with a tenant API key in
`Authorization` and the buyer JWT in `X-Buyer-Authorization`. Gateway forwarded
both headers to `agent`, `agent` called the real trade service with the buyer
JWT, and the response carried the seeded coupon:

```json
{
  "reply": "您当前持有的优惠券：优惠券 2：chat-e2e-...（状态 AVAILABLE）",
  "trace": [
    {"tool": "get_coupons", "outcome": "success", "result": "优惠券 2：...（状态 AVAILABLE）"}
  ],
  "telemetry": {"llm_calls": 2, "llm_usage_protocol": "openai"}
}
```

The local endpoint proves gateway header forwarding, agent routing, buyer
identity binding and the trade tool call; it does not measure the external LLM
provider's model quality.

### Mock payment and shipping channels

With all three channels set to `mock` on `trade-service`, a physical checkout
returned the mock payment instruction and then moved the physical task through
the worker's mock carrier:

```text
begin={"tradeId":10,"checkoutId":77,"amountCents":2790,"provider":"mock",
       "providerTradeNo":"MOCK-PAY-10","payUrl":"mock://pay/10"}
callback=200
fulfillment_task=SHIPPED  shipment_ref=MOCK-77-75-1
```

The payment callback still carried the HMAC signature and remained the only
settlement path; shipping moved the task to `SHIPPED` with a shipment reference.

## Boundaries

- This is local single-node Compose evidence. Seckill campaigns and production
  provider integrations remain out of scope for this run.
- Mock payment/shipping/refund prove orchestration, idempotency and state
  transitions; they do not move real funds or parcels.
- The chat loop used a deterministic local LLM endpoint; external provider
  credentials were not required and model output quality was not measured.
