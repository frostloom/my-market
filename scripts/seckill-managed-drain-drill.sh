#!/usr/bin/env bash
# Repeatable managed-drain, cutover and rollback drill in isolated resources.
#
# Starts a disposable MySQL container on a private high port, seeds one real
# policy2 managed cohort through storetest, runs seckillctl managed-drain
# against it, and renders the Compose cutover overlay in both directions.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

for tool in docker go python3; do
  command -v "$tool" >/dev/null 2>&1 || { echo "missing required tool: $tool" >&2; exit 1; }
done

PORT="${SECKILL_DRILL_PORT:-23327}"
if [ "$PORT" -lt 20000 ] || [ "$PORT" -gt 65535 ]; then
  echo "SECKILL_DRILL_PORT must be a private high port (>=20000)" >&2
  exit 1
fi
if (echo >/dev/tcp/127.0.0.1/"$PORT") >/dev/null 2>&1; then
  echo "port $PORT is already in use; pass SECKILL_DRILL_PORT" >&2
  exit 1
fi

CONTAINER="mm-seckill-drill-$$"
WORK="$(mktemp -d)"
KUSTOMIZE_DIR="$(mktemp -d "$ROOT/deploy/kustomize/overlays/.java-seckill-drill.XXXXXX")"
cleanup() {
  docker rm -f "$CONTAINER" >/dev/null 2>&1 || true
  rm -rf "$WORK" "$KUSTOMIZE_DIR"
}
trap cleanup EXIT

docker run -d --name "$CONTAINER" \
  -e MYSQL_ROOT_PASSWORD=drill-only \
  -p "127.0.0.1:${PORT}:3306" \
  mysql:8.0.40 >/dev/null

ready=0
for _ in $(seq 1 90); do
  if docker exec "$CONTAINER" mysqladmin ping -h127.0.0.1 -uroot -pdrill-only --silent >/dev/null 2>&1; then
    ready=1
    break
  fi
  sleep 1
done
[ "$ready" = 1 ] || { echo "isolated MySQL did not become ready" >&2; exit 1; }

docker exec -i "$CONTAINER" sh -ec 'export MYSQL_PWD=drill-only; mysql -uroot --default-character-set=utf8mb4' \
  < services/billing/scripts/schema.sql
docker exec -i "$CONTAINER" sh -ec 'export MYSQL_PWD=drill-only; mysql -uroot --default-character-set=utf8mb4' \
  < scripts/r4-verification-bootstrap.sql

echo "== real managed cohort through seckillctl managed-drain"
SECKILL_TEST_MYSQL_DSN="root:drill-only@tcp(127.0.0.1:${PORT})/?parseTime=true" \
  go test ./services/mall-seckill/cmd/seckillctl \
  -run '^TestManagedDrainCLIRealCohort$' -count=1 -v

echo "== Compose cutover and rollback render"
export CONTROL_PLANE_TOKEN=drill-only
export KC_BOOTSTRAP_ADMIN_PASSWORD=drill-only
export MARKET_SERVICE_CLIENT_ID=drill-only
export MARKET_SERVICE_CLIENT_SECRET=drill-only
export PAY_CALLBACK_SECRET=drill-only
export BEHAVIOR_ACTOR_SALT=drill-only

docker compose -f deploy/compose/docker-compose.yml \
  -f deploy/compose/docker-compose.java-seckill.yml \
  --profile mall --profile commerce config --format json > "$WORK/cutover.json"
docker compose -f deploy/compose/docker-compose.yml \
  --profile mall --profile commerce config --format json > "$WORK/rollback.json"

python3 - "$WORK/cutover.json" "$WORK/rollback.json" <<'PY'
import json, sys

cutover = json.load(open(sys.argv[1]))
rollback = json.load(open(sys.argv[2]))

def assert_cutover(doc):
    services = doc["services"]
    trade = services["trade-service"]["environment"]
    assert trade["ROCKETMQ_SECKILL_CONSUMER_ENABLED"] == "true", trade.get("ROCKETMQ_SECKILL_CONSUMER_ENABLED")
    consumer = services["mall-seckill-consumer"]
    assert int(consumer.get("deploy", {}).get("replicas", 1)) == 0, consumer.get("deploy")
    bff = services["mall-bff"]["environment"]
    assert bff["SECKILL_ORDER_ADDR"] == "trade-service:9091", bff.get("SECKILL_ORDER_ADDR")

def assert_rollback(doc):
    services = doc["services"]
    trade = services["trade-service"]["environment"]
    assert str(trade.get("ROCKETMQ_SECKILL_CONSUMER_ENABLED", "false")).lower() != "true"
    consumer = services["mall-seckill-consumer"]
    assert int(consumer.get("deploy", {}).get("replicas", 1)) != 0
    bff = services["mall-bff"]["environment"]
    assert not bff.get("SECKILL_ORDER_ADDR"), bff.get("SECKILL_ORDER_ADDR")

assert_cutover(cutover)
assert_rollback(rollback)
print("compose cutover/rollback assertions passed")
PY

if command -v kubectl >/dev/null 2>&1; then
  cat > "$KUSTOMIZE_DIR/kustomization.yaml" <<'YAML'
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - ../kind
components:
  - ../../components/java-seckill
YAML
  kubectl kustomize "$KUSTOMIZE_DIR" > "$WORK/k8s-cutover.yaml"
  kubectl kustomize deploy/kustomize/overlays/kind > "$WORK/k8s-rollback.yaml"
  python3 - "$WORK/k8s-cutover.yaml" "$WORK/k8s-rollback.yaml" <<'PY'
import re, sys

def docs(path):
    return [d for d in re.split(r"(?m)^---\s*$", open(path).read()) if d.strip()]

def named(doc, kind, name):
    return f"kind: {kind}" in doc and re.search(rf"(?m)^\s*name: {re.escape(name)}\s*$", doc)

def assert_cutover(path):
    documents = docs(path)
    config = next(d for d in documents if named(d, "ConfigMap", "commerce-config"))
    assert 'ROCKETMQ_SECKILL_CONSUMER_ENABLED: "true"' in config
    assert "SECKILL_ORDER_ADDR: trade-service:9091" in config
    assert not any(named(d, "Deployment", "mall-seckill-consumer") for d in documents)
    assert not any(named(d, "HorizontalPodAutoscaler", "mall-seckill-consumer") for d in documents)

def assert_rollback(path):
    documents = docs(path)
    config = next(d for d in documents if named(d, "ConfigMap", "commerce-config"))
    assert 'ROCKETMQ_SECKILL_CONSUMER_ENABLED: "false"' in config
    assert "SECKILL_ORDER_ADDR: trade-service:9091" not in config
    assert any(named(d, "Deployment", "mall-seckill-consumer") for d in documents)
    assert any(named(d, "HorizontalPodAutoscaler", "mall-seckill-consumer") for d in documents)

assert_cutover(sys.argv[1])
assert_rollback(sys.argv[2])
print("kustomize cutover/rollback assertions passed")
PY
fi

echo "seckill managed-drain cohort and cutover/rollback drill passed"
