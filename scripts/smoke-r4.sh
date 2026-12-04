#!/usr/bin/env bash
# R4 smoke wrapper. The private-target refusal (compose project, container/volume
# owner labels, SQL/Redis ownership markers, owner-only env file, private port)
# lives in scripts/r4_verify_common.py and runs before any write, so this wrapper
# only locates the checkout. No machine-specific path is required: the root comes
# from this script's location, so a clone or another worktree works unchanged.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
[[ -f "$ROOT/scripts/r4_smoke.py" && -f "$ROOT/scripts/r4_verify_common.py" ]] || {
  printf 'not an R4 verification checkout: %s\n' "$ROOT" >&2
  exit 2
}
[[ -f "$ROOT/deploy/compose/docker-compose.r4-verify.yml" ]] || {
  printf 'missing private verification compose file under %s\n' "$ROOT" >&2
  exit 2
}
python3 -u "$ROOT/scripts/r4_smoke.py"
