#!/usr/bin/env bash
# Refuse to touch anything this benchmark did not create.
#
# The benchmark is allowed to stop its own containers, drop its own schemas and
# delete its own Redis keys. It is never allowed to do that to the product stack
# or to the R4 verification stack, both of which live on the same Docker daemon.
# Every destructive command in run-suite.py and the adapter scripts sources this
# file first, so a wrong COMPOSE_PROJECT_NAME or a copied command cannot reach
# production data.
#
# Usage:
#   source benchmarks/polyglot/scripts/assert-owned.sh
#   assert_owned_project            # verify the compose project is ours
#   assert_owned_container <name>   # verify one container carries our label
set -euo pipefail

BENCH_OWNER_LABEL="bench.owner=polyglot-bench"
BENCH_PROJECT="${BENCH_PROJECT:-polyglot-bench}"
FORBIDDEN_PROJECTS=(my-market my-market-r4-verify)

# assert_owned_project fails unless the requested project is the benchmark's own
# and is not one of the product projects.
assert_owned_project() {
  local project="${1:-$BENCH_PROJECT}"
  local forbidden
  for forbidden in "${FORBIDDEN_PROJECTS[@]}"; do
    if [[ "$project" == "$forbidden" ]]; then
      printf 'refusing to operate on product project %q\n' "$project" >&2
      return 1
    fi
  done
  if [[ "$project" != "$BENCH_PROJECT" ]]; then
    printf 'refusing to operate on unexpected project %q (expected %q)\n' "$project" "$BENCH_PROJECT" >&2
    return 1
  fi
}

# assert_owned_container fails unless the named container exists and carries the
# benchmark ownership label.
assert_owned_container() {
  local name="$1"
  local label
  label="$(docker inspect --format '{{ index .Config.Labels "bench.owner" }}' "$name" 2>/dev/null || true)"
  if [[ "$label" != "polyglot-bench" ]]; then
    printf 'refusing to operate on container %q without the benchmark owner label\n' "$name" >&2
    return 1
  fi
}

# assert_owned_schema fails unless the schema name carries the benchmark prefix,
# so a cleanup loop can never DROP a product schema.
assert_owned_schema() {
  local schema="$1"
  local prefix="${BENCH_SCHEMA_PREFIX:-bench_}"
  if [[ "$schema" != "$prefix"* ]]; then
    printf 'refusing to drop schema %q without the %q prefix\n' "$schema" "$prefix" >&2
    return 1
  fi
}

# assert_owned_redis_prefix fails unless every key the caller is about to delete
# carries the benchmark prefix.
assert_owned_redis_prefix() {
  local prefix="${BENCH_REDIS_PREFIX:-bench:}"
  local key
  for key in "$@"; do
    if [[ "$key" != "$prefix"* ]]; then
      printf 'refusing to delete Redis key %q without the %q prefix\n' "$key" "$prefix" >&2
      return 1
    fi
  done
}
