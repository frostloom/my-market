# R4 policy2 legacy-boundary resolution — 2026-12-12

## Decision

The tests describe the authoritative contract:

- A legacy timeout/sync pass that meets a policy2 ticket returns
  `seckill.ErrPolicyNotReady`, advances its own cursor, and performs no authority
  RPC or state change.
- The legacy create-order pass sees due policy2 intents. It decodes the
  immutable intent, durably defers a not-ready policy2 row for 30 seconds, and
  surfaces the typed error without spending retry budget or calling the legacy
  order authority.
- The managed worker continues to own policy2 creation through its independent
  `PullManagedCreate` path.

This replaces the earlier silent-skip/filter behavior recorded in the
`e9e89d16` freeze manifest.

## Reproduction before the fix

On the private `my-market-r4-verify` MySQL with an owned random schema, exactly
the seven manifest failures reproduced:

```
TestTask6b2bFix1LegacyLoopsRefuseManagedActivity (missing, legacy)
TestTask6b2bFix2CompletePolicy2RefusedByLegacy
TestTask3IntentGuardIdentityAndCursorProgress (policy2, missing_nonlegacy)
TestTask3Policy2NeverUsesLegacyTimeout
TestTask3Fix1PolicyDeferralMakesLegacyPagesFair
TestTask3Fix1PolicyDeferralSQLFailureRollsBack
TestTask3Policy2OutboxDoesNotCallLegacyAuthority
```

Two older tests also encoded the previous contract and were renamed and updated
together:

- `TestPullOutboxReturnsManagedIntentForTypedDeferral`
- `TestLegacyLoopsReportManagedTicketNotReady`

## Verification

Fresh commands run from the dirty development worktree:

```text
go test ./services/mall-seckill/internal/store ./services/mall-seckill/internal/consumer \
  -run '<the nine policy/outbox tests>' -count=1
PASS

go test -race ./services/mall-seckill/internal/store ./services/mall-seckill/internal/consumer \
  -run '<the nine policy/outbox tests>' -count=2
PASS

go test ./services/mall-seckill/... -count=1
PASS (internal/store: 407.658s)

CGO_ENABLED=0 go build ./...
go vet ./services/mall-seckill/...
make verify-platform-plans
git diff --check
PASS
```

The database-backed tests used the private loopback endpoint and the fixture's
random `market_test_<32hex>` schema; no live `market` schema was used.

## Remaining boundary

The freeze manifest is intentionally unchanged. It still records what was
observed at `e9e89d16`, including the now-resolved known limit, because the
freeze collector refuses a dirty worktree. A collected re-freeze must be run
after these changes are committed in a clean worktree.

This resolution changes the legacy/managed routing contract. It does not add a
new live RocketMQ or broker run; those still require the normal collected R4
acceptance path.
