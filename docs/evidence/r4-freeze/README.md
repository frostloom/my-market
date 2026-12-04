# R4 Freeze Manifest

`manifest.json` binds the merged R4 baseline that later plans consume: the git
SHA, the SQL/Proto/go.sum set hashes, the deployed image digests, the Topic and
Consumer Group names, the commands that were actually run with their real exit
codes, and the limits that were not verified.

It is produced by `tools/freeze-r4` and validated against
`docs/architecture/migrations/r4-freeze-manifest.schema.json`.

## Regenerate

```bash
go run ./tools/freeze-r4 \
  --output docs/evidence/r4-freeze/manifest.json \
  --results docs/evidence/r4-freeze/observed-results.json
```

The collector reads git and the working tree; it never boots containers or runs
tests itself. Test evidence comes from `observed-results.json`, so a manifest can
only record runs someone actually performed.

`collect` refuses a dirty working tree. A manifest must name a commit, and an
uncommitted tree has no commit that describes what ran.

## What each field means

| Field | Source |
|---|---|
| `git_sha` | `git rev-parse HEAD` at collection time |
| `schema_sha256` | every `git ls-files '*.sql'`, set-hashed |
| `proto_sha256` | every `git ls-files '*.proto'`, set-hashed |
| `go_sum_sha256` | raw bytes of `go.sum` |
| `docker_image_digests` | `docker inspect .Image` of the running private containers |
| `kafka_topics` | topics present on the private Kafka broker |
| `rocketmq_topics` | business topics on the private RocketMQ broker |
| `consumer_groups` | configured groups (not probe groups standing in for production) |
| `test_commands` | unique commands from `test_results` |
| `test_results` | one observed run each, with `exit_code`, `status`, evidence path and what it did not prove |
| `known_limits` | blocking gaps and signed-off non-blocking scope |
| `rollback_entrypoints` | real paths/commands that exist at this SHA |

Set-hash algorithm (from the merge gate): sort relative paths by UTF-8 byte
order, emit one `<hex_sha256>  <path>\n` line per file, SHA-256 the
concatenation. Paths must be relative and free of CR/LF.

## Reading the frozen baseline honestly

The manifest records a baseline that is **not fully green**. At freeze time
`docs/evidence/r4-freeze/observed-results.json` carries:

- **7 failing seckill tests** that reproduce at merge commit `53e89aea` itself.
  The legacy loops skip policy2 silently while the tests added in the same
  commit assert `ErrPolicyNotReady` is returned. Recorded in `known_limits`, not
  hidden behind a PASS.
- `scripts/r4_verify_suite.py` exits 1 because it still points `MARKET_MYSQL_DSN`
  at `market`; 111 tests refuse that schema by design.
- `scripts/smoke-r4.sh` fails under the deployed managed-ingress runtime with
  `MALL_40001`, because it seeds legacy policy0 activities.
- The performance gate is **not** claimed. One of eight load rounds met
  P99<100ms; sustained QPS, list/order P99 and HPA curves are untested.

A schema-valid manifest proves the structure is complete. It does not prove the
business path is correct — that is what `test_results` and `known_limits` are for.

## Environment names

The private run used these variables. Only names are recorded; values live in
`deploy/compose/.env.r4-verify` (mode 0600, gitignored) and are never written
here or passed in argv.

`MYSQL_ROOT_PASSWORD`, `CONTROL_PLANE_TOKEN`, `PAY_CALLBACK_SECRET`,
`MALLMQ_ENDPOINT`, `MALLMQ_PLAINTEXT`, `SECKILL_TRANSPORT`,
`ORDER_TASK_TRANSPORT`, `SECKILL_MANAGED_INGRESS`, `SECKILL_MANAGED_TASKS`,
`MALL_ADMIN_ORIGIN`, `MALL_ADMIN_CSRF_SECRET`.
