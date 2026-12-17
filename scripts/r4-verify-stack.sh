#!/usr/bin/env bash
# Task9 private stack preflight/boot. No parent compose is ever invoked.
# The repo root is derived from this script, never a committed absolute worktree
# path, so the same wrapper works from a clone or any worktree. Every write is
# still gated by the private project name plus the r4.verification.owner labels
# on containers and volumes, and by the owner-only env file.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OWNER=task9-020a775-r4-seckill
PROJECT=my-market-r4-verify
ENVFILE="$ROOT/deploy/compose/.env.r4-verify"
COMPOSE="$ROOT/deploy/compose/docker-compose.r4-verify.yml"
[[ -f "$COMPOSE" ]] || { printf 'missing private compose file under %s\n' "$ROOT" >&2; exit 2; }
# Inspect ownership before touching an existing private project or volume.
ids=$(docker ps -aq --filter "label=com.docker.compose.project=$PROJECT")
for id in $ids; do
  [[ $(docker inspect --format '{{index .Config.Labels "r4.verification.owner"}}' "$id") == "$OWNER" ]] || { printf 'private container ownership mismatch\n' >&2; exit 2; }
  [[ $(docker inspect --format '{{index .Config.Labels "com.docker.compose.project.working_dir"}}' "$id") == "$ROOT/deploy/compose" ]] || { printf 'private project directory mismatch\n' >&2; exit 2; }
done
for v in $(docker volume ls -q --filter "label=com.docker.compose.project=$PROJECT"); do
  [[ $(docker volume inspect --format '{{index .Labels "r4.verification.owner"}}' "$v") == "$OWNER" ]] || { printf 'private volume ownership mismatch\n' >&2; exit 2; }
done
if [[ -z "$ids" ]]; then
  python3 - <<'PY'
import socket
for p in [28090,28080,23307,26381,39092]:
 s=socket.socket();s.bind(('127.0.0.1',p));s.close()
print('private ports checked before creation')
PY
fi
if [[ ! -f "$ENVFILE" ]]; then
  # Ports must be free on first start; no tuning of host/network limits.
  python3 - <<'PY'
import socket
for p in [28090,28080,23307,26381,39092]:
 s=socket.socket();s.bind(('127.0.0.1',p));s.close()
print('private ports available: 28090 28080 23307 26381 39092')
PY
  umask 077
  python3 - "$ENVFILE" <<'PY'
import os,secrets,sys
p=sys.argv[1]
with open(p,'x') as f:
 for k in ['MYSQL_ROOT_PASSWORD','CONTROL_PLANE_TOKEN','PAY_CALLBACK_SECRET']:
  f.write(k+'='+secrets.token_hex(32)+'\n')
 f.write('R4_IMAGE_TAG=020a775-task9\nAGENT_LLM_API_KEY=\n')
os.chmod(p,0o600)
PY
fi
if stat -c '%a' "$ENVFILE" >/dev/null 2>&1; then
  ENV_MODE=$(stat -c '%a' "$ENVFILE")
else
  ENV_MODE=$(stat -f '%Lp' "$ENVFILE")
fi
[[ "$ENV_MODE" == 600 ]] || { printf 'private env must be owner-only\n' >&2; exit 2; }
git check-ignore -q "$ENVFILE" || { printf 'private env not ignored\n' >&2; exit 2; }
DC=(docker compose --env-file "$ENVFILE" -p "$PROJECT" -f "$COMPOSE")
"${DC[@]}" --profile tools config --quiet
"${DC[@]}" --profile tools build
"${DC[@]}" up -d --wait --wait-timeout 240
# Authenticate mysql using container environment, never expose credentials in argv.
"${DC[@]}" exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot --default-character-set=utf8mb4' < "$ROOT/scripts/seed-plans.sql"
"${DC[@]}" exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot --default-character-set=utf8mb4' < "$ROOT/scripts/seed-goods.sql"
"${DC[@]}" exec -T redis redis-cli SET r4:verification:owner "$OWNER"
"${DC[@]}" exec -T mysql sh -c 'n=$(MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -N -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=\"market\""); [ "$n" = 22 ] || exit 1'
"${DC[@]}" ps --format json
printf 'PRIVATE R4 STACK READY\n'
