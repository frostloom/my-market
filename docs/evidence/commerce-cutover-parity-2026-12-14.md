# Commerce cutover parity: 2026-12-14

This records the first real post-cutover parity run against the Compose stack
with `COMMERCE_ENTRY=java`.

## Environment

- Go BFF: `http://127.0.0.1:18090`, switched to refuse ordinary commerce paths.
- Java Trade: `http://127.0.0.1:18092`.
- Keycloak: local `my-market` realm; temporary buyer created and deleted through
  Admin API, then signed in through the real PKCE browser flow.
- Commerce and Billing: the existing local MySQL databases.
- Go seckill API: kept on the Go entry.

The latest `mall-bff` image was rebuilt so the test exercised the checked-out
`COMMERCE_ENTRY` gate rather than a stale image. The Keycloak confidential
service-client secret was aligned with `MARKET_SERVICE_CLIENT_SECRET` before the
run; without that, Go service calls returned `401`.

## Command

```bash
MARKET_E2E_BASE_URL=http://127.0.0.1:18090 \
MARKET_E2E_JAVA_BASE_URL=http://127.0.0.1:18092 \
MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD=... \
MARKET_E2E_MYSQL_DSN='root:...@tcp(127.0.0.1:3307)/commerce?parseTime=true' \
MARKET_E2E_BILLING_MYSQL_DSN='root:...@tcp(127.0.0.1:3307)/ai_gateway?parseTime=true' \
MARKET_E2E_CALLBACK_SECRET=... \
go test ./tests/e2e -run '^TestCommerceParity$' -count=1 -v
```

## Result

```text
PASS TestCommerceParity 6.73s
PASS javaRechargeCreditsAiBalance                1.47s
PASS javaMonthlyCardActivatesBillingSubscription 4.83s
PASS javaOrdinaryPurchaseReplacesGoWritePath     0.33s
PASS seckillReservationIsStillServedByGo         0.06s
SKIP legacyRechargeStillWorks
```

The skipped subtest is the pre-cutover Go recharge baseline; the two Java
recharge/subscription subtests exercise the replacement paths. The run proved:

- Java catalogue → cart → checkout → order read;
- Go BFF rejects `/api/v1/goods` with `503` after cutover;
- Java CREDIT purchase creates a real Go Billing topup;
- with `COMMERCE_REFUND_CHANNEL=mock`, the paid AI line accepts a buyer
  after-sale request, a merchant approves it, the operator executes it, Billing
  reverses the credit, and the request reaches `SUCCEEDED`;
- Java monthly purchase creates a real active Billing subscription;
- Go seckill listing remains reachable.

## Limits

- This is local Compose evidence, not a Kubernetes or production canary.
- The default `COMMERCE_ENTRY` remains `go`; this run set it explicitly.
- Billing identities were seeded for the disposable test buyer/workspace.
