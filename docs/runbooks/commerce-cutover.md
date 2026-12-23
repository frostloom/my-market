# Commerce cutover runbook

> **2026-12-12:** the browser frontends and their deployment assets have been
> removed pending a unified redesign. References below to Customer, Merchant,
> Operations, `packages/web`, and nginx are historical verification records;
> the Java/Go API runbooks remain current.

Written 2026-12-10. This is the operational side of Plan 3 Task 12 ("switch the
entry, stop the old write path") and Plan 4 Task 11 ("connect Go seckill to Java
trade authority"). It records what the switches are, what each one actually
changes, how to verify a flip, and — the part that matters most — what is **not**
ready to flip yet and why.

Read this with the code open. Every claim here names the file that implements it.

---

## 1. The two entries

The platform has two implementations of "buy something": the Go `mall-bff` and
the Java `trade-service`. They must never both serve the same path — that is two
orders written for one purchase. Which one answers is a single deployment value.

| Value | `mall-bff` | `trade-service` |
|---|---|---|
| `COMMERCE_ENTRY=java` (default or empty) | answers `/api/v1/{categories,goods,cart,orders,payments}` `503`, naming Java | serves `/api/{cart,checkout,orders,payments,...}` |
| `COMMERCE_ENTRY=go` (explicit rollback) | serves `/api/v1/{categories,goods,cart,orders,payments}` | not the entry |

The switch is read in exactly one place — `services/mall-bff/router.go`
(`commerceEntryIsJava`, and the `switchedAway` middleware on the commerce
group). It is passed by `deploy/compose/docker-compose.yml` on the **`mall-bff`**
service.

> **Fixed 2026-12-10:** the value was previously passed only to
> `mall-order-worker`, which does not read it. Setting `COMMERCE_ENTRY=java`
> changed nothing that served a request, while Java was already answering the
> same paths — the exact double-write the switch exists to prevent.
> `deploy/compose/cutover_test.go` now pins that the reader receives it and that
> the default is `java`. An unknown value fails `mall-bff` startup; an explicit
> `go` remains the one-variable rollback.

### What is verified before flipping

`tests/e2e/commerce_parity_test.go` (`TestCommerceParity`) is the contract test.
Run it against the **pre-cutover** stack to pin the baseline, then against the
**post-cutover** stack:

```bash
# default Java entry: Java answers the cart, the Go BFF refuses the same path
MARKET_E2E_BASE_URL=http://127.0.0.1:18090 \
MARKET_E2E_JAVA_BASE_URL=http://127.0.0.1:18092 \
MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD=... \
MARKET_E2E_MYSQL_DSN='.../commerce?...' \
MARKET_E2E_BILLING_MYSQL_DSN='.../ai_gateway?...' \
MARKET_E2E_CALLBACK_SECRET=... \
go test ./tests/e2e -run TestCommerceParity -v
```

`deploy/compose/docker-compose.yml` also defaults Trade's `BILLING_TARGET` to
`billing:9101` and `BILLING_CONTROL_TOKEN` to the shared control-plane token,
so CREDIT and subscription fulfillment reach Billing without extra environment
wiring.

The post-cutover subtests are:

- `javaRechargeCreditsAiBalance` — Java CREDIT purchase reaches Go Billing and
  leaves one `mall-credit` topup; the paid line also accepts a buyer after-sale
  request and stops at `REQUESTED` because no refund channel is configured;
- `javaMonthlyCardActivatesBillingSubscription` — Java subscription purchase
  activates the Billing plan for the buyer's workspace;
- `javaOrdinaryPurchaseReplacesGoWritePath` — catalogue, cart, checkout and
  order read stay in Java while the Go BFF returns `503`;
- `seckillReservationIsStillServedByGo`.

`legacyRechargeStillWorks` remains the pre-cutover baseline and is skipped when
`MARKET_E2E_JAVA_BASE_URL` is set. The Java tests create and immediately delete
a temporary customer, then obtain its JWT through the same PKCE browser flow as
the customer application.

### Flipping and rolling back

```bash
# default state (Java is the entry)
docker compose --profile mall --profile commerce up -d mall-bff

# roll back to the legacy Go entry (one variable, one recreate)
COMMERCE_ENTRY=go docker compose --profile mall --profile commerce up -d mall-bff
```

Because Go is refused rather than stopped, the rollback is one variable and one
recreate. Nothing is deleted; no data is migrated.

**Not done:** the old Go write path is not deleted. The plan's Step 3 says "stop
the old write path"; the code makes it refuse, which is the safe half. Deleting
`mall-goods`/`mall-order`/`mall-bff` is a separate change and is not made here.

---

## 2. Seckill authority

There are now **three** switches, and the invariant is that at most one order
authority writes at a time.

| Switch | Service | Default | What it does |
|---|---|---|---|
| `SECKILL_MANAGED_INGRESS` | `mall-seckill` (API) | `off` | new buys use `S` vouchers and the RocketMQ command; needs `SECKILL_TRANSPORT=rocketmq` and a complete quote+lease layout |
| `SECKILL_MANAGED_TASKS` | `mall-seckill-consumer` | `off` | the Go consumer writes policy2 orders into `market.seckill_orders` |
| `ROCKETMQ_SECKILL_CONSUMER_ENABLED` | `trade-service` | `false` | the Java consumer writes reservations into `commerce.seckill_reservation` |
| `SECKILL_ORDER_ADDR` | `mall-seckill-consumer`; `mall-bff` | consumer `mall-order:9112`; BFF empty | consumer uses it as its full authority target; when set, BFF routes only S-voucher query/payment to Java and leaves ordinary orders on legacy |
| `COMMERCE_PAYMENT_CHANNEL` | `trade-service` | `none` | `none` settles only by signed callback with no outbound provider request; `mock` returns local verification instructions; `http` creates the provider payment through an explicitly configured signed adapter |
| `COMMERCE_SHIPPING_CHANNEL` | `trade-service` | `none` | `none` leaves physical fulfilment `READY`; `mock` is local verification only; `http` calls an explicitly configured signed carrier adapter |
| `COMMERCE_REFUND_CHANNEL` | `trade-service` | `none` | `none` refuses every refund; `mock` is local E2E only; `http` calls an explicitly configured signed provider adapter |

The `http` payment channel requires:

| Variable | Meaning |
|---|---|
| `COMMERCE_PAYMENT_HTTP_ENDPOINT` | absolute `http(s)` payment creation URL |
| `COMMERCE_PAYMENT_HTTP_SECRET` | HMAC-SHA256 secret for the exact JSON body |
| `COMMERCE_PAYMENT_HTTP_TIMEOUT_SECONDS` | provider call timeout, default 5s, maximum 30s |

The request is exact JSON
`{"tradeId":…,"amountCents":…,"paymentRef":"payment:<tradeId>"}` with
`Idempotency-Key: <paymentRef>` and `X-Payment-Signature: <hex HMAC>`. A 2xx
response must contain
`{"status":"PENDING","provider":"…","providerTradeNo":"…","payUrl":"https://…"}`.
The begin response returns `provider`, `providerTradeNo` and `payUrl`; a 4xx is
an explicit provider refusal; timeouts, 5xx and malformed success bodies are
unknown outcomes. Settlement still requires the HMAC-signed callback and never
follows from a successful begin alone.

The `http` refund channel requires:

| Variable | Meaning |
|---|---|
| `COMMERCE_REFUND_HTTP_ENDPOINT` | absolute `http(s)` refund URL |
| `COMMERCE_REFUND_HTTP_SECRET` | HMAC-SHA256 secret for the exact JSON body |
| `COMMERCE_REFUND_HTTP_TIMEOUT_SECONDS` | provider call timeout, default 5s, maximum 30s |

The request is exact JSON
`{"requestId":…,"amountCents":…,"refundRef":"…"}` with
`Idempotency-Key: <refundRef>` and `X-Refund-Signature: <hex HMAC>`. A 2xx
response must contain `{"status":"SUCCEEDED","refundedCents":…}`; a 4xx is an
explicit refusal; timeouts, 5xx and malformed success bodies are unknown
outcomes and never mark the refund succeeded.

The `http` carrier channel requires:

| Variable | Meaning |
|---|---|
| `COMMERCE_SHIPPING_HTTP_ENDPOINT` | absolute `http(s)` shipment URL |
| `COMMERCE_SHIPPING_HTTP_SECRET` | HMAC-SHA256 secret for the exact JSON body |
| `COMMERCE_SHIPPING_HTTP_TIMEOUT_SECONDS` | carrier call timeout, default 5s, maximum 30s |

The request is exact JSON
`{"orderId":…,"lineId":…,"quantity":…,"shipmentRef":"…"}` with
`Idempotency-Key: <shipmentRef>` and `X-Shipment-Signature: <hex HMAC>`. A 2xx
response must contain `{"status":"ACCEPTED","trackingRef":"…"}`. A non-empty
tracking reference records `SHIPPED`; a 4xx refuses the shipment and leaves it
`READY`; timeouts, 5xx, malformed responses and successful responses without a
tracking reference record an unknown outcome and retry with the same reference.
The deployment must provide a carrier-specific network route before the
default-deny egress policy can reach an external endpoint.

All switches are declared explicitly in `deploy/compose/docker-compose.yml`;
`deploy/compose/seckill_authority_test.go` pins the conservative defaults and the
Java gRPC endpoint configuration. `deploy/compose/shipping_test.go` and
`deploy/compose/payment_test.go` pin the channel defaults and HTTP variables.

### Java authority endpoint

The Go consumer's `ORDER_ADDR` (`services/mall-seckill/cmd/consumer/main.go`)
dials the **gRPC** `OrderService` for every create, state read and timeout
(`CreateSeckillOrder`, `GetSeckillOrderState`, `ExpireSeckillOrder`). Trade now
serves those three RPCs on internal port `9091`, protected by exactly one
`x-control-token`; Compose exposes that endpoint for explicit cutover.

**What the handover still needs:**

1. Old-channel drain execution and rollback proof. The generated Go client's
   cross-language create/state/expiry acceptance against `trade-service:9091`
   passed on 2026-12-12. `seckillctl managed-drain` now supplies the read-only
   handover gate; its first run against the local `market` schema returned
   `ready=true` with both counts at zero on 2026-12-13. A real managed cohort
   still has to be drained and recorded before the authority moves.
2. The Java payment lifecycle now covers `BeginPayment`, `MarkPaid`,
   `GetOrder`, tenant-scoped `ListOrders`, unpaid cancel, unfulfilled refund and
   its leased execution core.
   A matched success converts the allocation hold to sold and creates one
   fulfilment task; timeout releases an unpaid hold; a READY task can be
   cancelled into one durable refund intent. The worker remains dark until a
   real refund-channel adapter is supplied. Remaining work is that adapter,
   real provider wiring and the old-channel drain proof.
3. The Java consumer applies `release_requested` with strict
   `ACTIVE_CAMPAIGN` / `CAMPAIGN_ENDED` reasons. An active release is sellable
   again; a post-close release moves the held unit to ordinary stock. Managed
   buyer cancellation reaches Java's token-protected `CancelOrder` RPC through
   the BFF. Go now also publishes `ACTIVE_CAMPAIGN` before a managed conflict
   compensation returns its local unit; no publisher or publish failure leaves
   the compensation pending. A durable campaign-end bridge for returning the
   whole unsold allocation is now written in the same SQL transaction as a
   successful stop, relayed with at-least-once delivery, and applied by Java
   idempotently. Java also consumes `promotion.prepare`, allocates the Trade
   inventory once, and binds Go's external allocation id to its own allocation
   through the existing unique `idem_key`; create and campaign-end resolve that
   mapping before touching stock.

Until those exist, the correct state is what the compose now states: Go's
consumer stays the authority, both managed flags default `off`, and Java's
consumer stays `false`.

### The drain/rollback sequence (once the above exists)

Documented here so the eventual flip is not improvised:

1. **Drain.** Set `SECKILL_MANAGED_INGRESS=off` on the API. New buys go back to
   `M` vouchers (legacy Kafka path); no new `S` reservations are minted.
2. **Prove the drain.** Run the read-only gate against the exact `market` schema:

   ```bash
   SECKILL_MANAGED_INGRESS=off \
   MARKET_MYSQL_DSN='...' \
   seckillctl managed-drain
   ```

   It counts only unfinished **policy2 create** outbox rows (`kind=1`,
   `status IN (1,3)`) and `S` tickets still in `queued` or `pending_payment`.
   Legacy/restock outbox rows, done policy2 intents, `M` tickets, paid tickets
   and fulfilled tickets do not block the gate. The two counts come from one
   SQL statement snapshot.

   Exit `0` and `"ready":true` are the only authorization to continue. Exit `1`
   means ingress is still enabled or a count is non-zero. Exit `2` means the
   ingress value, MySQL configuration/read, or resource close failed; stdout is
   empty, so there is no partial success count to misread. Do not move while
   either non-zero count is visible.
3. **Hand over.** Start Java's consumer with a **new** group (never
   `mall_seckill_persist_v2` — that is the frozen R4 group), then set
   `SECKILL_MANAGED_TASKS=off` on Go and set `SECKILL_ORDER_ADDR=trade-service:9091`
   for both the Go authority target and the BFF S-voucher payment/list split.
   The two writers must never overlap.
4. **Verify.** The reconciliation test
   (`tests/e2e/analytics_reconcile_test.go`, `-tags e2e_analytics`) checks
   ClickHouse facts against MySQL vouchers for a cohort; run it after the
   handover against the new authority's schema.
5. **Roll back** by reversing 3→1. The Go consumer's group was never reset, so
   it resumes where it left off. Clear the BFF switch at the same time so S
   payments return to the old authority rather than pointing at a rolled-back
   consumer target.

---

## 3. Frontend

The three frontends now sign in through Keycloak (public client `commerce-edge`,
PKCE) and are served by nginx, which also proxies `/api` and `/v1` so the page
and the API are one origin — the Java services have no CORS.

Deployment configuration reaches a built page through `/config.js`, written at
container start from the environment (`deploy/docker/web-entrypoint.sh`). That is
what lets one image run in every environment without a rebuild.

| Variable | Meaning |
|---|---|
| `VITE_OIDC_ISSUER` | the realm URL **the browser** can reach; must be the same string the services verify |
| `VITE_OIDC_CLIENT_ID` | `commerce-edge` |
| `VITE_OIDC_REDIRECT_URI` | must be registered on the client; defaults to the page origin |
| `VITE_OIDC_REGISTRATION` | `on` shows the signup entry; set to `off` to hide it and match the realm's `registrationAllowed` |
| `VITE_CUSTOMER_WEB_URL` | customer-web origin used by the operations-web signup page's buyer link |
| `VITE_OPERATIONS_WEB_URL` | operations-web origin used by the customer-web signup page's merchant link |

### Password recovery

A buyer who forgets their password uses "忘记密码" on the login form. That flow
needs three things, and each one fails silently on its own:

| Piece | Where | Fails how |
|---|---|---|
| `resetPasswordAllowed` | realm | the link disappears — the honest failure |
| `UPDATE_PASSWORD` in `requiredActions` | realm | link opens, says "account updated", password unchanged |
| `smtpServer` + a running mail host | realm + compose | page says "check your inbox", nothing is sent |

> **Fixed 2026-12-10:** all three were broken in the checked-in realm.
>
> 1. `requiredActions` declared only `CONFIGURE_TOTP`. An import treats that
>    array as the complete set, so `UPDATE_PASSWORD` was never registered. A
>    valid, unexpired reset link consumed its token, found no action to run, and
>    rendered "Your account has been updated" — with the password untouched.
>    Verified in a real browser before the fix.
> 2. The realm had no `smtpServer`. Keycloak's SMTP settings are a **realm
>    attribute**, not CLI or environment configuration — setting
>    `KC_SPI_EMAIL_SMTP_*` on the container has no effect (measured on 26.4.2).
>    Without one, the reset request is accepted, the page says to check an
>    inbox, and the send throws server-side.
>
> The realm now carries both, and `RealmExportTest` asserts each: the action is
> enabled, and the SMTP block has a host, a port and a From address.
> `deploy/compose/mail_test.go` asserts the realm's mail host and port are a
> service the stack actually defines.

Locally the mail host is **Mailpit** (`mailpit:1025` inside the network,
`127.0.0.1:18026` for the inbox). Both compose files start it and Keycloak waits
for it to be healthy. The full path was driven in a real browser against a
freshly imported realm: request → mail arrives in Mailpit → link opens
`kc-passwd-update-form` → new password stored → the old one is refused and the
new one signs in.

A shared environment replaces the realm's `smtpServer` in the Keycloak console
(Realm settings → Email) — it is not deployable configuration, so there is no
environment variable to set. Whatever it points at must be reachable from the
Keycloak pod; `deploy/compose/mail_test.go` only checks the local stacks, which
is where the checked-in realm is used.

### Operations-console accounts

The operations console has no sign-up page. An operator account is created by
someone who already holds an administrator credential, and the account must
carry `platform-operator` (or `admin`) before any of its queues answer — the
edge and trade-service controllers check the realm role on every request.

```bash
KC_BOOTSTRAP_ADMIN_PASSWORD=... bash scripts/dev/provision-operator.sh <username> [email]
```

The script creates the user with a random temporary password (written to a
`umask 077` temp file, never to argv, deleted on exit), grants
`platform-operator`, and sets `requiredActions=[UPDATE_PASSWORD,
CONFIGURE_TOTP]`. The operator signs in once with the temporary password,
replaces it, and then enrols TOTP before reaching the console.

**Why MFA is a composite role.** The browser flow's `conditional-user-role`
authenticator reads `condUserRole` as **one role name** — measured on 26.4.2,
the bytecode passes the whole string to `KeycloakModelUtils.getRoleFromString`
and never splits it — and Keycloak ANDs the conditions inside a sub-flow. There
is therefore no "either role" syntax: two conditions would mean "holds both".
The realm declares `mfa-required` as a marker with no permissions behind it,
and `platform-operator` and `admin` are composites of it. The condition names
`mfa-required`; granting a privileged role grants the marker with it.

> **Fixed 2026-12-10:** the realm shipped `"condUserRole":
> "platform-operator,admin"`. Keycloak looked that string up whole, found no
> such role, and logged `Invalid role name submitted` on **every** sign-in
> (`ConditionalRoleAuthenticator`). The condition returned false, the
> CONDITIONAL sub-flow was disabled, and MFA was skipped for everyone — the
> operators included. Sign-in itself still worked, which is why nothing caught
> it: the browser completed the flow and only the second factor was missing.
> The old assertion checked `contains("platform-operator") && contains("admin")`
> on the raw string, which the broken value satisfies. Verified after the fix
> against a freshly imported realm: a customer gets a code straight from the
> login form, and an operator is sent to `CONFIGURE_TOTP`.

> **Fixed the same day:** the required actions were ordered `CONFIGURE_TOTP`
> (priority 10) before `UPDATE_PASSWORD` (20), and Keycloak runs the lower
> priority first — measured by swapping them and watching which page rendered
> first. An operator therefore bound the authenticator while the administrator's
> temporary password was still valid. `UPDATE_PASSWORD` is now 10 and
> `CONFIGURE_TOTP` is 20; `RealmExportTest` fails if the order is inverted.

### Merchant onboarding

Opening a merchant is two acts, and the console now has one form for each:

| Form | Endpoint | Who it creates an application for |
|---|---|---|
| 开店申请 | `POST /api/merchants/applications` | the caller — the applicant is the verified token's subject |
| 平台开通 | `POST /api/merchants/applications/on-behalf` | the merchant named in the body; operators only |

The second one exists because the first is self-service by construction. On the
operations console the token belongs to the operator, so filling in 开店申请
opens the operator's own shop — the opposite of onboarding a merchant. The
on-behalf route names the applicant, and the operator check is what keeps a
body-supplied subject from being an impersonation hole: a customer calling it
gets 403 and nothing is written.

Either way the application is PENDING. Opening an account is not approving it,
so the queue decides, exactly as for a self-service application.

The queue shows the applicant's `subjectId` alongside the shop name. The
operator's decision is about a person, and two applications can share a shop
name — a phone number does not identify an account.

> **Fixed 2026-12-10:** the console had no way to turn an application down, and
> one subject holds at most one pending application. A mistyped shop name or an
> application sent by mistake therefore blocked that subject from applying
> again forever: no route moved the row out of PENDING, and no screen offered
> one. `POST /api/merchants/applications/{id}/reject` now moves it to REJECTED
> — conditional on the version and the current status, exactly like approval,
> and minting nothing. The row is kept as the record of the decision.
>
> Verified against a live edge and MySQL: an operator opens an application for
> a merchant's subject, the merchant's `/api/me/shops` is empty until approval
> and holds the shop as `OWNER` after it; rejecting frees the slot and the same
> subject's next application is accepted.

#### The merchant's own side

The merchant console (`apps/merchant-web`) shows no shop screen while the caller
runs no shop, and an empty shop list is three different facts: never applied,
waiting for review, and turned down. `GET /api/merchants/applications/mine`
answers from the verified subject — the caller never names whose application
they want — with the latest row whatever its status, or **204** when there is
none. The console renders the form on 204, a status card on PENDING (no form: a
second application is a 409, because one subject holds at most one pending
application), and the form again on REJECTED — which is exactly what the
rejection route's freed slot makes legal.

"Latest" is by id, not by status: a subject who was rejected and resubmitted
holds two rows, and the screen must show the one that is waiting.

> **Fixed 2026-12-11:** the merchant side of onboarding was unreachable. The
> application routes existed, but no merchant-facing screen called them:
> `merchant-web`'s empty state told the merchant to apply "on the platform" and
> offered no such screen, and the applicant had no way to read their own
> application — so a pending or rejected one looked identical to never having
> applied, and the only move was to resubmit into a 409.
>
> Verified in a browser against a live edge, MySQL and Keycloak: a signed-in
> customer submits the form (201), sees 审核中 with the application's id and
> phone; a reload shows the same state; an operator's approval followed by
> 刷新状态 replaces the page with the shop's product screen, the shop picked as
> current; a second subject opened via 平台开通 sees 审核中, and after a
> rejection the card says 未通过 and the form submits a corrected application.

### Self-registration

The sign-in page offers a "注册新账号" entry that opens the signup page. The
user chooses 买家 or 商家: buyer registration returns to the storefront, while
merchant registration returns to `/merchant/onboarding` to submit a shop
application. Both use Keycloak's `/protocol/openid-connect/registrations`
endpoint with the same PKCE callback, so `completeLogin` signs the new account
in without a second path.

`defaultRole` is `customer`, so self-registration never grants
`platform-operator` or `admin`. The signup page offers only 买家 and 商家;
operator accounts are provisioned in Keycloak by an administrator, and operator
routes and APIs require `platform-operator` or `admin` with TOTP. Merchant pages
accept the `customer` identity during onboarding, while service APIs enforce
shop membership for every merchant action.

Two facts decide whether the entry appears:

- the realm's `registrationAllowed` in `deploy/keycloak/realm/my-market-realm.json`;
- the frontends' `VITE_OIDC_REGISTRATION` value (`on` by default, `off` hides the entry).

Both signup pages keep 买家 and 商家 switchable at all times; selecting a role
changes the highlighted tab without leaving the page. Pressing 立即注册 starts
the selected registration. When the selected role belongs to the other web app,
the page hands off with `autostart=1` so that app starts Keycloak registration
immediately instead of asking for another click. The handoff uses
`VITE_CUSTOMER_WEB_URL` and `VITE_OPERATIONS_WEB_URL`, which default to the
local Vite ports `http://127.0.0.1:5273` and `http://127.0.0.1:5274`.

Sign-in stays the default identity entry. The signup pages' 登录 buttons open
Keycloak's authorization endpoint directly, and both apps show 登录 before 注册
in the signed-out header. The Keycloak-hosted registration and sign-in pages use
the repository theme `deploy/keycloak/themes/my-market`
(`realm.loginTheme = my-market`) with the same flat brand-color hero, product
photography, white card, and two-column form layout as the signup pages. The theme routes the sign-in page's
注册 links to the app signup chooser derived from the flow's `redirect_uri`, and
the registration page offers 切换注册方式 back to that chooser. The realm
defaults to `zh-CN`; both local compose stacks and the Kind overlays mount the
theme into `/opt/keycloak/themes/my-market`.

The signup pages and Keycloak registration form change with the selected role:

- **买家** uses the orange shopper palette and storefront lamp photography; the
  form collects 用户名、邮箱、密码、确认密码、昵称.
- **商家** uses the pine-green merchant palette and desk-workbench photography;
  the form collects 用户名、邮箱、密码、确认密码、联系人姓名、联系电话、店铺名称.
  `shopName` and `contactPhone` are Keycloak user-profile attributes defined in
  the realm export's `components` (`declarative-user-profile`) and emitted by
  `commerce-edge` protocol mappers, so `/merchant/onboarding` prefills both
  fields from the session claims after registration.

Both apps add an `app` marker to their OIDC redirect URI
(`/auth/callback?app=buyer` and `/auth/callback?app=merchant`) so the theme can
select the correct buyer or merchant form and assets without hardcoding origins.
Keep those redirect URIs in the allowed list when deploying to a shared
Keycloak.

> **Fixed 2026-12-10:** the realm was opened with `passwordPolicy` alongside it.
> Until then every account came from the admin console, so the realm carried no
> policy and nothing constrained a password. Once anyone can register, the
> policy is what keeps `1` from being a credential:
> `length(10) and notUsername(undefined)`.
>
> **Corrected the same day:** the policy first included `notEmail(undefined)`,
> and that rule does not belong on a self-registration form. Measured against a
> live 26.4.2 importing this file: registering with a password equal to the
> email address answers `302` with a code — the page signs the buyer in — but
> the stored user has `requiredActions=[UPDATE_PASSWORD]` and **no credentials
> at all**, so every later sign-in says "Invalid username or password" and the
> buyer has no way out. The identical registration with `notEmail` removed
> stores the password normally, and `length`/`notUsername` both render their
> refusals on the form. `RealmExportTest` now fails if `notEmail` comes back.

> **Corrected 2026-12-10:** the client first built the registration URL as
> `.../protocol/openid-connect/auth?kc_action=register`. Keycloak 26.4.2
> **accepts and ignores** that parameter — it answers with the ordinary login
> form, so a buyer who pressed "register" was shown a sign-in they could not
> complete, with no error anywhere. The sign-up form is served at
> `.../protocol/openid-connect/registrations`, which takes the same PKCE and
> `state` parameters and returns a code the same callback redeems. Verified
> against a live 26.4.2: the registrations endpoint renders `kc-register-form`,
> a password under the policy is refused with "Invalid password: minimum length
> 10", a valid one redirects to `127.0.0.1:18093/?code=…&state=…`, and the
> exchange returns a token whose roles are exactly
> `[offline_access, uma_authorization, customer]` with audience `my-market-api`.

### One issuer, two resolutions

A Keycloak writes its own `KC_HOSTNAME` into every token's `iss` and into the
`issuer` of its discovery document, so one stack has exactly one issuer string.
Two things then have to hold at once:

- every service verifies that string (`MARKET_OIDC_ISSUER`), and
- the browser is sent to that string (`WEB_OIDC_ISSUER`).

In compose both default to `http://keycloak:8080/realms/my-market`. That is a
container name, so the **host needs an `/etc/hosts` entry** for the browser to
resolve it:

```
127.0.0.1 keycloak
```

With that entry the same string works on both sides: containers resolve
`keycloak` on the compose network, the browser resolves it to the published
port. Without it the discovery request itself fails and the login button does
nothing.

> **Fixed 2026-12-10:** `WEB_OIDC_ISSUER` used to default to
> `http://127.0.0.1:8080/...` while the services verified
> `http://keycloak:8080/...`. The stack's Keycloak advertises the latter (it is
> `KC_HOSTNAME`), so discovery from the browser returned an issuer naming a host
> the browser cannot resolve, and the login form's `action` pointed there too.
> `deploy/compose/issuer_contract_test.go` now pins both: the browser and the
> services must use the same issuer, and it must be the one `KC_HOSTNAME`
> produces.

The other stack, `deploy/keycloak/compose.yml`, pins `KC_HOSTNAME` to
`http://127.0.0.1:8080` and needs no hosts entry — but its tokens have a
different `iss`, so the two stacks' tokens are not interchangeable. Use it when
you want a browser-only login without touching `/etc/hosts`; use the main
compose when the services must accept the token too.

The frontends are in profiles `[commerce, web]`; the services they proxy to are
in `[commerce]` and `[analytics]`; Keycloak is in `[identity, mall]`. A working
login therefore needs all of them up at once:

```bash
docker compose --profile identity --profile commerce --profile web up -d
```

`--profile web` alone starts only the three web containers, whose upstreams and
identity provider are then absent.

The realm registers the dev ports (`5173`–`5175` from `.claude/launch.json`, and
`5273`–`5275` from the Playwright suite) and the compose ports (`18093`–`18095`),
on both `127.0.0.1` and `localhost`, in `redirectUris`, `webOrigins` and
`post.logout.redirect.uris` — all three lists, because sign-out lands on the
third one. `deploy/compose/web_login_test.go` holds the two in step: every
`*_WEB_REDIRECT_URI` default in the compose file must be registered, and the
realm must register no port that nothing publishes. A new environment needs its
own origin added to `deploy/keycloak/realm/my-market-realm.json` (or set in
Keycloak directly) or the login redirect will be refused.

Verified 2026-12-10 against a Keycloak 26.4.2 importing this exact file: the
authorize endpoint renders the login form for `127.0.0.1:18093/` and answers
`invalid_redirect_uri` for an unregistered port; a full authorize → form → code
→ token exchange on `18093` returns an access token and a refresh token.

### Refresh tokens

The page keeps tokens in memory and uses the refresh grant when the bearer is
within 30 s of expiry. Verified end to end with `packages/web`'s own
`completeLogin`/`refreshTokens` against the live realm: the exchange returns a
refresh token, the refresh grant returns a new access token, and the handshake
values are cleared before the code is redeemed.

One trap worth knowing when writing probes: redeeming the *same* code twice
(the second time with a wrong verifier) makes Keycloak drop the authenticated
client session, and every later refresh of the first response's refresh token
then answers `invalid_grant: Session doesn't have required client`. That is
correct provider behaviour, not a client bug — a page that follows
`completeLogin` clears the handshake and never replays the code. A probe that
tests "wrong verifier is rejected" must therefore use a fresh login for its
refresh check.

### What the image build caught that no unit test did

Building `deploy/docker/web-service.Dockerfile` for the first time surfaced two
defects, both now pinned by tests:

1. **`.dockerignore` excluded `deploy/`.** That line exists to keep the Go
   service images' context small, but the frontend Dockerfile COPYs
   `deploy/docker/web-entrypoint.sh` and `deploy/docker/nginx.conf.template` —
   and Docker does not enter an excluded directory, so the build failed at
   checksum time with `not found`. The line is gone; `deploy/` is a few hundred
   KB and `deploy/compose/.env` is still excluded on its own line.
   `deploy/compose/docker_context_test.go` now asserts that every `COPY` source
   in `deploy/docker/*.Dockerfile` is inside the build context.

2. **The nginx proxy table was missing two trade-service prefixes.** The
   template sent `/api/catalog/*` and `/api/me/*` to the edge; the edge owns
   `/api/products` and `/api/me/{shops,workspaces}`, but trade owns
   `/api/catalog/products`, `/api/me/coupons` and `/api/me/reviews`. A page
   calling any of those three got the edge's 404 for a route that exists.
   `deploy/compose/nginx_routing_test.go` parses both services'
   `@RequestMapping`s and asserts the table routes every trade path to trade
   and no edge path to trade — so a new controller cannot silently fall through.

Verified after both fixes: the image builds; a container on `18199` answers
`/healthz` 200, serves the hashed asset and the SPA fallback, writes
`/config.js` from its environment, and logs `/api/cart`, `/api/catalog/products`,
`/api/me/coupons`, `/api/me/reviews` going to `TRADE_UPSTREAM` while
`/api/products`, `/api/conversations`, `/api/me/shops`, `/api/reports` go to
`EDGE_UPSTREAM`.

### Trying it locally

```bash
# once: let the browser resolve the same issuer the services verify
printf '127.0.0.1 keycloak\n' | sudo tee -a /etc/hosts

# the identity provider, the services the pages proxy to, and the pages
KC_BOOTSTRAP_ADMIN_PASSWORD=... \
  docker compose --profile identity --profile commerce --profile web up -d

# or one app against the dev proxy
pnpm --filter @my-market/customer-web dev --port 5173
```

Open `http://127.0.0.1:18093/` (the compose build) or `http://127.0.0.1:5173/`
(the dev server) — the gate shows 使用统一账号登录, which redirects to Keycloak
and back. The dev server serves `apps/<app>/public/config.js`, which is the
empty-object placeholder, so the build-time `VITE_OIDC_*` values (or the
defaults in `bootSession`) apply; only the image's entrypoint writes real values
into it.

Password recovery mail lands in **Mailpit** at `http://127.0.0.1:18026` — open
that inbox after pressing 忘记密码. Both compose files start Mailpit and Keycloak
waits for it, so no extra step is needed; if the inbox is empty, the realm's
`smtpServer` was overridden to something unreachable (see "Password recovery").

---

## 4. The K8s side of the same entry

The frontends proxy `/api` and `/v1` to four Services. Two of them — `query-api`
and the AI `gateway` — had no manifests at all: the web Deployment named them,
nothing created them, and every `/v1` request would have been a 502 while the
pod stayed healthy (nginx answers `/healthz` itself).

`deploy/kustomize/base/deployment-ai.yaml` and `service-ai.yaml` now declare
both, with:

- `gateway` on `18080` — probes hit `/`, because the gateway has no `/healthz`
  route (the same judgement compose's healthcheck makes);
- `query-api` on `18120` — probes hit `/healthz`, which it serves;
- credentials from `gateway-tokens` (control-plane, admin, agent-internal) and
  `clickhouse-credentials`, all `optional: true`, so a deployment that has not
  injected them starts and fails closed on the feature that needs them rather
  than never becoming Ready;
- no datasource: the gateway keeps no state (billing holds balance, keys and
  bills) and query-api reads ClickHouse. `ownsDatabaseEndpoints` reads that from
  the image name, not from a missing env key.

`deploy/kustomize/base/upstream_test.go` holds the set together: every
`*_UPSTREAM` a web Deployment sets must name a Service in the same render. It
failed on exactly those two names before the manifests existed, and it is
mutation-checked by deleting a Service.

All eight workloads now declare a startup, readiness and liveness probe —
`TestEveryDeploymentHasAStartupProbe` enforces the kustomize standard's
minimum, which until now only the three Java services met.

**Still not covered:** ClickHouse, Redis, RocketMQ, Kafka and Keycloak are
third-party and have no manifests here. A cluster with no ClickHouse reaches
`query-api` and gets its 503, which is the designed behaviour; a cluster with no
Redis leaves the gateway's rate limiter without a backend.
