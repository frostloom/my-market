#!/usr/bin/env bash
# Task 2 Step 4：起 Keycloak、建一次性 Smoke 用户、跑 OIDC Smoke、拆环境。
#
# 这个脚本只用于本地验收。它创建的 smoke-customer 是一个真实可登录的账号，
# 所以密码随机生成、只写在 0600 的临时文件里，环境拆掉后一并删除。
#
# 用法：
#   bash scripts/dev/oidc/run-smoke.sh
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
cd "$ROOT"

ISSUER=http://127.0.0.1:8080
REALM=my-market
SMOKE_USER=smoke-customer
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"; bash scripts/dev/seed-keycloak.sh down >/dev/null 2>&1 || true' EXIT

umask 077
printf '%s' "$(openssl rand -hex 16)" > "$WORK/admin-pw"
printf '%s' "$(openssl rand -hex 16)" > "$WORK/user-pw"

admin_token() {
  # 必须用 printf 管道而不是 here-string：`<<<` 会在请求体末尾补一个换行，
  # 密码就被改写成 "…\n"，Keycloak 校验的是整串，于是稳定返回 401。
  printf 'grant_type=password&client_id=admin-cli&username=admin&password=%s' \
    "$(cat "$WORK/admin-pw")" \
    | curl -fsS -X POST --data-binary @- \
        "$ISSUER/realms/master/protocol/openid-connect/token" \
    | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["access_token"])'
}

KC_BOOTSTRAP_ADMIN_PASSWORD="$(cat "$WORK/admin-pw")" bash scripts/dev/seed-keycloak.sh

TOKEN="$(admin_token)"
AUTH=(-H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json')

# The user payload is built in a file so the password never appears in argv.
python3 -I - "$WORK" <<'PY'
import json, sys, pathlib
work = pathlib.Path(sys.argv[1])
json.dump({
    "username": "smoke-customer",
    "enabled": True,
    "email": "smoke-customer@example.invalid",
    "emailVerified": True,
    "credentials": [{
        "type": "password",
        "value": (work / "user-pw").read_text(),
        "temporary": False,
    }],
    "requiredActions": [],
}, (work / "user.json").open("w"))
PY

status="$(curl -sS -o /dev/null -w '%{http_code}' -X POST "${AUTH[@]}" \
  --data-binary @"$WORK/user.json" "$ISSUER/admin/realms/$REALM/users")"
if [[ "$status" != "201" && "$status" != "409" ]]; then
  printf 'creating the smoke user failed with HTTP %s\n' "$status" >&2
  exit 1
fi

# Keycloak generates the confidential client's secret at first start; read it
# into a file rather than passing it through argv.
client_id="$(curl -fsS "${AUTH[@]}" \
  "$ISSUER/admin/realms/$REALM/clients?clientId=commerce-edge-service" \
  | python3 -I -c 'import json,sys; print(json.load(sys.stdin)[0]["id"])')"
curl -fsS "${AUTH[@]}" "$ISSUER/admin/realms/$REALM/clients/$client_id/client-secret" \
  | python3 -I -c 'import json,sys,pathlib; pathlib.Path(sys.argv[1]).write_text(json.load(sys.stdin)["value"])' \
    "$WORK/client-secret"

SMOKE_USER="$SMOKE_USER" \
SMOKE_PW_FILE="$WORK/user-pw" \
SMOKE_CLIENT_SECRET_FILE="$WORK/client-secret" \
  python3 -I scripts/dev/oidc/oidc_smoke.py
