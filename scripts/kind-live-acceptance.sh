#!/usr/bin/env bash
# Run the live commerce API acceptance suite against a disposable Kind cluster.
#
# The script builds only the Edge and Trade images, applies the minimal
# kind-live overlay, port-forwards Edge, Trade and Keycloak, and runs
# TestLocalAcceptanceGapsLive. Local overrides:
#   KIND_CLUSTER (default my-market-live-ci)
#   NAMESPACE (default my-market-smoke)
#   EDGE_PORT / TRADE_PORT / KEYCLOAK_PORT (default 38091 / 38092 / 38081)
#   SKIP_BUILD=1 reuse images already loaded into the cluster
#   KEEP_CLUSTER=1 keep a cluster this script created for inspection
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

KIND_CLUSTER="${KIND_CLUSTER:-my-market-live-ci}"
NAMESPACE="${NAMESPACE:-my-market-smoke}"
EDGE_PORT="${EDGE_PORT:-38091}"
TRADE_PORT="${TRADE_PORT:-38092}"
KEYCLOAK_PORT="${KEYCLOAK_PORT:-38081}"
KEEP_CLUSTER="${KEEP_CLUSTER:-0}"
SKIP_BUILD="${SKIP_BUILD:-0}"

for tool in kind kubectl docker go python3 curl; do
  command -v "$tool" >/dev/null 2>&1 || { echo "missing required tool: $tool" >&2; exit 1; }
done

require_free_port() {
  local name="$1" port="$2"
  if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
    echo "$name port $port is already in use; pass EDGE_PORT/TRADE_PORT/KEYCLOAK_PORT overrides" >&2
    exit 1
  fi
}
require_free_port edge "$EDGE_PORT"
require_free_port trade "$TRADE_PORT"
require_free_port keycloak "$KEYCLOAK_PORT"

CREATED_CLUSTER=0
PORT_FORWARD_PIDS=()
CLEANUP_FILES=()
cleanup() {
  for pid in "${PORT_FORWARD_PIDS[@]:-}"; do
    if [ -n "${pid:-}" ]; then kill "$pid" 2>/dev/null || true; fi
  done
  for file in "${CLEANUP_FILES[@]:-}"; do
    if [ -n "${file:-}" ]; then rm -f "$file"; fi
  done
  if [ "$CREATED_CLUSTER" = "1" ] && [ "$KEEP_CLUSTER" != "1" ]; then
    kind delete cluster --name "$KIND_CLUSTER" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT INT TERM

if ! kind get clusters 2>/dev/null | grep -qx "$KIND_CLUSTER"; then
  echo "creating Kind cluster $KIND_CLUSTER"
  kind create cluster --name "$KIND_CLUSTER" --wait 180s
  CREATED_CLUSTER=1
fi
KUBECTL=(kubectl --context "kind-$KIND_CLUSTER" -n "$NAMESPACE")

if [ "$SKIP_BUILD" != "1" ]; then
  for image in commerce-edge trade-service; do
    module="services:commerce:$image"
    if [ "$image" = "commerce-edge" ]; then
      module="services:commerce:edge"
    fi
    echo "building my-market/$image:local from :$module"
    docker build -f deploy/docker/java-service.Dockerfile \
      --build-arg SVC="$module" \
      -t "my-market/$image:local" .
    kind load docker-image "my-market/$image:local" --name "$KIND_CLUSTER"
  done
fi

"${KUBECTL[@]}" create namespace "$NAMESPACE" --dry-run=client -o yaml | "${KUBECTL[@]}" apply -f - >/dev/null
"${KUBECTL[@]}" create configmap keycloak-realm \
  --from-file=my-market-realm.json=deploy/keycloak/realm/my-market-realm.json \
  --dry-run=client -o yaml | "${KUBECTL[@]}" apply -f - >/dev/null
theme_args=()
while IFS= read -r theme_file; do
  theme_args+=("--from-file=$(basename "$theme_file")=$theme_file")
done < <(find deploy/keycloak/themes/my-market/login -type f | sort)
"${KUBECTL[@]}" create configmap keycloak-theme \
  "${theme_args[@]}" \
  --dry-run=client -o yaml | "${KUBECTL[@]}" apply --server-side --field-manager=my-market-kind-live --force-conflicts -f - >/dev/null

MANIFEST="$(mktemp)"
CLEANUP_FILES+=("$MANIFEST")
kubectl kustomize deploy/kustomize/overlays/kind-live > "$MANIFEST"
"${KUBECTL[@]}" apply -f "$MANIFEST"

for deployment in mysql keycloak; do
  "${KUBECTL[@]}" rollout status "deployment/$deployment" --timeout=300s
done

# The migration Job may race MySQL's first start; the base Job intentionally
# has backoffLimit 0, so an operator retries it once dependencies are ready.
if [ "$("${KUBECTL[@]}" get job commerce-migrate -o jsonpath='{.status.succeeded}' 2>/dev/null || true)" != "1" ]; then
  "${KUBECTL[@]}" delete job commerce-migrate --ignore-not-found >/dev/null 2>&1 || true
  "${KUBECTL[@]}" apply -f "$MANIFEST" >/dev/null
fi
"${KUBECTL[@]}" wait --for=condition=complete job/commerce-migrate --timeout=300s

for deployment in commerce-edge trade-service; do
  "${KUBECTL[@]}" rollout status "deployment/$deployment" --timeout=360s
done

wait_http() {
  local name="$1" url="$2" attempts=0
  until curl -fsS "$url" >/dev/null 2>&1; do
    attempts=$((attempts + 1))
    if [ "$attempts" -ge 120 ]; then
      echo "$name did not become ready at $url" >&2
      return 1
    fi
    sleep 2
  done
}

start_forward() {
  local service="$1" port="$2" log
  log="$(mktemp)"
  CLEANUP_FILES+=("$log")
  "${KUBECTL[@]}" port-forward "service/$service" "$port:8080" >"$log" 2>&1 &
  PORT_FORWARD_PIDS+=("$!")
}

start_forward commerce-edge "$EDGE_PORT"
start_forward trade-service "$TRADE_PORT"
start_forward keycloak "$KEYCLOAK_PORT"

wait_http edge "http://127.0.0.1:$EDGE_PORT/health/readiness"
wait_http trade "http://127.0.0.1:$TRADE_PORT/health/readiness"
wait_http keycloak "http://127.0.0.1:$KEYCLOAK_PORT/realms/my-market/.well-known/openid-configuration"

MARKET_E2E_EDGE_URL="http://127.0.0.1:$EDGE_PORT" \
MARKET_E2E_TRADE_URL="http://127.0.0.1:$TRADE_PORT" \
MARKET_E2E_KEYCLOAK_URL="http://127.0.0.1:$KEYCLOAK_PORT" \
MARKET_E2E_OIDC_ISSUER="http://127.0.0.1:$KEYCLOAK_PORT/realms/my-market" \
MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD="${MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD:-CHANGEME-dev-only}" \
MARKET_E2E_CALLBACK_SECRET="${MARKET_E2E_CALLBACK_SECRET:-CHANGEME-dev-only}" \
go test -tags e2e_local_gaps ./tests/e2e -run '^TestLocalAcceptanceGapsLive$' -count=1 -v
