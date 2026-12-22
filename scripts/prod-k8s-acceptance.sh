#!/usr/bin/env bash
# Verify the repository surfaces required before exposing a production cluster.
#
# Usage:
#   scripts/prod-k8s-acceptance.sh [rendered-prod.yaml]
#
# With no manifest argument this validates the production preflight tooling,
# Kustomize overlays/components, observability contracts and backup drill docs.
# Pass a rendered production manifest (or a directory containing a Kustomize
# overlay) to also enforce digest pinning, HA replicas, managed dependencies,
# migration image parity, mTLS and the MySQL backup component.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

python3 -m unittest \
  scripts/test_verify_image_digests.py \
  scripts/test_verify_prod_manifest.py
go test ./tests/chaos/... ./deploy/kustomize/... -count=1
python3 -m py_compile scripts/verify-prod-manifest.py

if [ "$#" -gt 0 ]; then
  target="$1"
  manifest="$target"
  tmp=""
  if [ -d "$target" ]; then
    tmp="$(mktemp)"
    trap 'rm -f "$tmp"' EXIT
    kubectl kustomize "$target" > "$tmp"
    manifest="$tmp"
  fi
  python3 scripts/verify-prod-manifest.py "$manifest"
fi

echo "production Kubernetes acceptance preflight passed"
