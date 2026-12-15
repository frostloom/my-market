# Kind smoke: the manifests run in a real cluster

**Update 2026-12-15**: the full normal-chain rerun on a fresh cluster covers the
12 application Deployments and 9 dependency Deployments, initialization Jobs,
readiness/OIDC/dependency probes, NetworkPolicy and HPA metrics; see
`docs/evidence/kind-full-smoke-2026-12-15.md`. The original Java-only Task 8
Step 6 evidence follows.

**What this covers**: Plan 4 Task 8 Step 6. The manifest-level tests were green
while no cluster existed; this records what happened when the manifests were
applied to a real single-node Kind cluster, and what the cluster proved that the
manifest review could not.

Cluster: `kind` 0.33.0, Kubernetes v1.37.0, CNI `kindnetd`. Namespaces
`my-market-smoke` (dev overlay + smoke dependencies) and `my-market-canary`
(canary overlay). Images built locally and loaded with `kind load docker-image`.

The overlay used is `deploy/kustomize/overlays/kind`, which is `overlays/dev`
plus in-cluster MySQL, Keycloak and RocketMQ, with the images retagged `:local`
(the builds loaded into the node). It patches nothing: the workloads,
probes, PDBs, HPAs, NetworkPolicies and Secret references under test are the
base's, unchanged. A test (`TestTheSmokeOverlayAddsDependenciesWithoutPatchingWorkloads`)
fails if that stops being true.

## Result: every workload runs

| Object | State |
|---|---|
| `commerce-core` | 2/2 Ready, readiness `{"status":"UP"}` |
| `commerce-edge` | 2/2 Ready, readiness `{"status":"UP","datasource":"reachable"}` |
| `trade-service` | 2/2 Ready, readiness `{"status":"UP","datasource":"reachable"}` |
| `commerce-migrate` Job | `Completed`, "18 migration(s) applied" (smoke namespace) |
| PDB ×3 | `disruptionsAllowed` follows the replica count |
| HPA ×3 | real metrics once metrics-server was installed |
| NetworkPolicy ×3 | deny-by-default verified by probe |
| canary overlay | stable + canary workloads, Ingress split measured |

## Defects the smoke found

Each one was invisible to manifest review, and each is now pinned by a test that
was watched failing first. They are listed in the order they appeared, because
that order is what made the later ones visible.

### 1. A read-only root filesystem with no writable `/tmp`

Every pod in the first apply was `CrashLoopBackOff`:

```
WebServerException: Unable to create tempDir. java.io.tmpdir is set to /tmp
Caused by: FileSystemException: /tmp/tomcat.8080...: Read-only file system
```

`readOnlyRootFilesystem: true` is right; Tomcat and the JVM still write to
`/tmp` at startup. Fixed with an `emptyDir` mounted at `/tmp` on all three
Deployments and the migration Job. Test:
`TestReadOnlyContainersStillHaveAWritableTmp` (base files) and
`TestEveryRenderedWorkloadHasAWritableTmp` (every rendered overlay — the canary
workload had the same defect and lives in `overlays/canary/canary.yaml`, which
the first test does not read).

### 2. The migration Job's Secret had no `migration-password` key

`CreateContainerConfigError: couldn't find key migration-password`. The dev
overlay generated the `commerce-db` Secret with `url/username/password` only.
Fixed by adding the key. Test: `TestTheDevOverlayDefinesTheMigrationPassword`,
`TestEverySecretKeyIsDefinedByTheOverlays`.

### 3. An unreachable database was reported as a changed migration

With no MySQL Service, the Job failed with *"a migration changed after it was
applied"* — a false accusation against files that were fine. Flyway wraps both
a checksum mismatch and a failed connection in `FlywayException`;
`CommerceMigration.validate()` treated both as a mismatch. Fixed with
`Outcome.UNAVAILABLE` and `isConnectionFailure`, which walks the cause chain for
driver connection exceptions rather than matching message text. Tests:
`CommerceMigrationOutcomeTest` (3 cases), mutation-checked by forcing
`isConnectionFailure` to return false, which makes the unreachable case fail.

### 4. The base ConfigMap and NetworkPolicies named a namespace no overlay creates

The ConfigMap pinned `keycloak.my-market.svc` and `rocketmq-proxy.my-market.svc`,
and every NetworkPolicy selected `kubernetes.io/metadata.name: my-market` for
egress. Both overlays deploy into `my-market-dev` / `my-market-canary`; nothing
in the cluster owned the name `my-market`. Every edge and trade pod died with
`UnknownHostException`, and the policies matched no pods. Fixed by using short
service names (resolved by the pod's own DNS search domain) and a same-namespace
`podSelector: {}` for egress. Test:
`TestRenderedManifestsOnlyNameTheirOwnNamespace`, mutation-checked by restoring
the old ConfigMap value.

### 5. The edge had no datasource at all

`commerce-core` and `trade-service` take `SPRING_DATASOURCE_*` from the
`commerce-db` Secret; `commerce-edge` got only the ConfigMap. The catalog and
merchant-onboarding endpoints are gated on `spring.datasource.url`, so in the
cluster they silently did not exist — `GET /api/products` was 404, not 401 — and
readiness never dialled, so a stopped MySQL left the edge advertising UP. Fixed
by injecting the Secret and adding `spring.datasource.url` to the edge's
readiness keys. Test: `TestEveryDatabaseBackedWorkloadGetsTheDatasource`.

### 6. Trade's NetworkPolicy did not allow the OIDC issuer

Trade fetches the issuer's discovery document at startup. Its egress allowed
3306, 8081 and 9101 but not the issuer's 8080, so the pod died with *"Unable to
resolve the Configuration with the provided Issuer"* — a message that names the
issuer and never mentions a policy. Fixed by allowing 8080. Test:
`TestEveryWorkloadMayReachWhatItsReadinessRequires`, which derives the required
ports from each service's own `required-config-keys` and the base ConfigMap
rather than from a hardcoded table.

### 7. Dependency pods accepted every connection in the cluster

A probe pod with an unlabelled selector opened TCP connections to `mysql:3306`
and `rocketmq-proxy:8081`. The base's policies select the three workloads, so
those were isolated; the dependency pods had no policy at all, and a pod with no
policy accepts everything. Fixed with deny-by-default ingress policies for
mysql, keycloak, mailpit, namesrv, broker and proxy in the smoke overlay. Test:
`TestEverySmokeDependencyIsSelectedByADenyByDefaultPolicy`. Re-probed after the
fix: `mysql:3306 refused`.

### 8. The canary workload had no writable `/tmp`

Same failure as #1, in `canary.yaml`, which the base-level test never read. Test:
`TestEveryRenderedWorkloadHasAWritableTmp` (the rendered-overlay version).

### 9. The canary overlay deployed placeholder image tags

It set `trade-service` and left core, edge and the migration Job on the base's
`0.1.0` placeholder — images no build produces. Fixed by naming all three.
Test: `TestEveryOverlayChoosesEveryImageTag`.

### 10. Trade's NetworkPolicy did not admit the ingress controller

The canary overlay routes traffic to trade-service through an Ingress. The base
policy allowed only `commerce-edge` and `mall-bff`, so every request through the
Ingress was a 504 and the controller logged only "upstream timed out". Fixed by
adding an ingress-nginx ingress rule. Test:
`TestEveryIngressBackendAdmitsTheIngressController`.

## What the cluster proved live

### Readiness fails closed on a stopped database

MySQL scaled to zero; probes from inside the pods:

| Time | `commerce-edge` | `trade-service` |
|---|---|---|
| t+3 s | 503 `{"status":"DOWN","datasource":"timeout"}` | 503 `{"status":"DOWN","datasource":"unreachable"}` |
| … | 503 throughout | 503 throughout |

`/health/liveness` answered 200 `{"status":"UP"}` the whole time — liveness does
not dial, as designed. After MySQL returned, both answered
`{"status":"UP","datasource":"reachable"}` within 3 s.

This is the first time the readiness fix from `chaos/mysql-outage.md` was
observed in Kubernetes rather than in the compose stack. It is also how defect
#5 surfaced: before the edge had a datasource, the same drill left it at 200.

### HPA scales up and back down on real metrics

metrics-server v0.7.2 installed (the HPA reported `<unknown>` without it). Under
CPU load inside the edge pods:

| | replicas |
|---|---|
| before load | 2 |
| under load (`cpu: 1003%/70%`) | 6 (maxReplicas) |

Scale-down was observed in a second window, after Docker Desktop restarted and
every pod cold-started at once (JVM JIT made all three services hot). With the
load gone the HPAs stepped back down over the default stabilisation window:

| t | commerce-core | commerce-edge | trade-service |
|---|---|---|---|
| +240 s | 4 | 6 | 6 |
| +270 s | 2 | 6 | 6 |
| +300 s | 2 | 4 | 3 |
| +330 s | 2 | 2 | 2 |

All three settled at `minReplicas: 2`, and every readiness endpoint answered
`UP` with `datasource: reachable` afterwards.

### PDB blocks an eviction at the floor

With the deployment at one ready replica (`minAvailable: 1`),
`status.disruptionsAllowed` was `0`, and the eviction subresource refused:

```
Error from server (TooManyRequests): Cannot evict pod as it would violate the pod's disruption budget.
```

At three replicas the same call returned `201`. The PDB is doing the thing it
exists for, not merely existing.

### NetworkPolicy, both directions

- An unlabelled probe pod: TCP to `commerce-edge:8080` and `trade-service:8080`
  timed out (`000` from curl); TCP to the dependencies was refused after defect
  #7 was fixed.
- A probe labelled `commerce-edge`: `trade-service` returned 200, `keycloak`
  returned 200, and the dependency ports were reachable.

### The canary split, measured at the ingress

ingress-nginx v1.11.3, one host, two Ingresses (canary + stable), weight taken
from the `canary-routing` ConfigMap by the Kustomize replacement. Requests sent
from a pod in the cluster with `Host: trade.my-market.example`; upstream taken
from the controller's access log.

| Weight | Requests | To canary | To stable |
|---|---|---|---|
| 10 | 105 | 5 | 100 |
| 50 | 261 | 61 | 200 |
| 0 (rollback) | 200 | 0 | 200 |

Rollback is changing one number: the stable Deployment was never touched, and
the weight is the only value the two Ingresses read.

## What this does not prove

- **One node.** Every "HA" property is observed against a single control-plane
  node. PDB behaviour across a real node drain, and HPA scale-up past what one
  node can schedule, are not shown. The scale-up hit maxReplicas = 6 on a node
  that could hold them.
- **No mTLS handshake in that smoke run.** The `components/mtls` Certificates were
  not part of either overlay at that time. The later 2026-12-15 run wired the
  component into the overlays and verified cert-manager issuance, handshake,
  rejection and rotation on the `mall-bff -> mall-goods` path; see
  `docs/evidence/mtls-kind-2026-12-15.md`.
- **No browser.** The customer and operations web apps are not deployed.
- **Dependencies are smoke-grade.** MySQL, Keycloak and RocketMQ run single
  replica with `emptyDir` storage. No failover, no persistence, no auth on
  RocketMQ. Their topology in production is not what this overlay shows.
- **The performance gate.** Scale-up and scale-down were both observed, but
  no throughput or latency target is claimed.
- **The canary overlay's own dependencies** were applied from the kind overlay's
  manifests re-namespaced by hand, not by Kustomize. That is a property of this
  smoke run, not of the overlay; the canary overlay declares only the
  application.
- **The canary namespace's Job needed a second run.** Its first attempt used a
  stale `dev` image built before the Flyway fix and failed; after the image was
  reloaded the Job completed. That is expected: a Job pod template is immutable
  and a failed Job must be deleted before re-applying, which is the operator
  step `backoffLimit: 0` is designed to force.

## Reproducing

```bash
kind create cluster --name my-market-smoke
for img in commerce-core commerce-edge trade-service; do
  # The build arg is a Gradle module path without the leading colon.
  docker build -f deploy/docker/java-service.Dockerfile \
    --build-arg SVC="services:commerce:$img" -t "my-market/$img:local" .
  kind load docker-image "my-market/$img:local" --name my-market-smoke
done
kubectl create namespace my-market-smoke
kubectl -n my-market-smoke create configmap keycloak-realm \
  --from-file=my-market-realm.json=deploy/keycloak/realm/my-market-realm.json
kubectl -n my-market-smoke create configmap rocketmq-local-init \
  --from-file=rocketmq-local-init.sh=scripts/rocketmq-local-init.sh
kubectl kustomize deploy/kustomize/overlays/kind | kubectl -n my-market-smoke apply -f -
```

The two ConfigMaps are created out of band because Kustomize refuses to load
files outside the overlay directory; the overlay's header says so.
