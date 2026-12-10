#!/usr/bin/env bash
# 开通一个运营台账号：创建用户、授予 platform-operator、强制首登改密与 TOTP。
#
# 为什么需要这个脚本：运营台没有注册入口，realm 里也刻意没有预置用户
# （预置用户等于在仓库里放一个可登录的凭据）。在那之前，"给某人开运营台权限"
# 只有一条路——进 Keycloak 控制台手工点，而手工点最容易漏掉的恰恰是那一步
# 强制 MFA 的注册动作：账号建好、角色给了、密码能登，但操作员绕过了第二因子。
#
# 角色模型（deploy/keycloak/realm/my-market-realm.json）：
#   mfa-required   标记角色，本身不带任何权限
#   platform-operator / admin   composite，包含 mfa-required
# 浏览器流程的 conditional-user-role 只能写**一个**角色名，所以它指向
# mfa-required。授予 platform-operator 就等于同时拿到 mfa-required，
# 登录时被要求注册 TOTP。这里只授予 platform-operator，不直接授 mfa-required：
# 后者是组合的结果，不是可以单独发的权限。
#
# 密码不落在 argv、不落在磁盘的明文里：随机生成后写进 umask 077 的临时目录，
# 交给操作员后由他自己改掉（首次登录也强制改密）。脚本退出时删除。
#
# 用法：
#   KC_BOOTSTRAP_ADMIN_PASSWORD=... bash scripts/dev/provision-operator.sh <username> [email]
#
# 需要 Keycloak 已经起来（bash scripts/dev/seed-keycloak.sh），且 issuer 是
# 脚本里默认的 http://127.0.0.1:8080 —— 用 KC_ISSUER 覆盖。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

ISSUER="${KC_ISSUER:-http://127.0.0.1:8080}"
REALM="${KC_REALM:-my-market}"
ROLE=platform-operator

usage() {
  printf 'usage: %s <username> [email]\n' "$(basename "$0")" >&2
  exit 2
}

[[ $# -ge 1 && $# -le 2 ]] || usage
USERNAME="$1"
EMAIL="${2:-$1@example.invalid}"

# 用户名会成为 URL 路径段和查询参数，限制成安全字符集比事后转义可靠。
if [[ ! "$USERNAME" =~ ^[A-Za-z0-9][A-Za-z0-9._-]{1,63}$ ]]; then
  printf 'username must match [A-Za-z0-9][A-Za-z0-9._-]{1,63}: %s\n' "$USERNAME" >&2
  exit 2
fi

if [[ -z "${KC_BOOTSTRAP_ADMIN_PASSWORD:-}" ]]; then
  printf 'set KC_BOOTSTRAP_ADMIN_PASSWORD before running this script\n' >&2
  exit 2
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
umask 077

printf '%s' "$(openssl rand -base64 24 | tr -d '\n/+=' | cut -c1-24)" > "$WORK/operator-pw"

admin_token() {
  # printf 管道而不是 here-string：`<<<` 会在请求体末尾补换行，密码被改写成
  # "…\n"，Keycloak 校验整串，于是稳定 401。
  printf 'grant_type=password&client_id=admin-cli&username=admin&password=%s' \
    "$KC_BOOTSTRAP_ADMIN_PASSWORD" \
    | curl -fsS -X POST --data-binary @- \
        "$ISSUER/realms/master/protocol/openid-connect/token" \
    | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["access_token"])'
}

TOKEN="$(admin_token)"
AUTH=(-H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json')
BASE="$ISSUER/admin/realms/$REALM"

# 请求体走文件：密码不出现在 argv（ps 可见）里。
export USERNAME EMAIL WORK
python3 -I - <<'PY'
import json, os, pathlib
work = pathlib.Path(os.environ["WORK"])
json.dump({
    "username": os.environ["USERNAME"],
    "enabled": True,
    "email": os.environ["EMAIL"],
    "emailVerified": True,
    "credentials": [{
        "type": "password",
        "value": (work / "operator-pw").read_text(),
        "temporary": True,
    }],
    # 首登必须先改掉这里发的临时密码，再注册第二因子。UPDATE_PASSWORD 在前，
    # 否则操作员先用临时密码把 TOTP 绑上，临时密码就一直有效。
    "requiredActions": ["UPDATE_PASSWORD", "CONFIGURE_TOTP"],
}, (work / "user.json").open("w"))
PY

status="$(curl -sS -o "$WORK/create.out" -w '%{http_code}' -X POST "${AUTH[@]}" \
  --data-binary @"$WORK/user.json" "$BASE/users")"
case "$status" in
  201) ;;
  409)
    printf 'user %s already exists; not touching it (rotation is a separate, deliberate act)\n' \
      "$USERNAME" >&2
    exit 1
    ;;
  *)
    printf 'creating %s failed with HTTP %s: %s\n' "$USERNAME" "$status" \
      "$(head -c 300 "$WORK/create.out")" >&2
    exit 1
    ;;
esac

# 用 exact=true：不带它 Keycloak 做的是前缀搜索，"op" 会匹配到 "opuser"，
# 于是给错的人授了权。
user_id="$(curl -fsS "${AUTH[@]}" --get --data-urlencode "username=$USERNAME" \
  --data-urlencode 'exact=true' "$BASE/users" \
  | python3 -I -c 'import json,sys; users=json.load(sys.stdin); assert len(users)==1, users; print(users[0]["id"])')"

# 角色表示直接取服务端的，而不是手写 name 字段：composite 的 containerId 等
# 字段在请求里缺失会被拒绝，取回来原样提交最稳。
# 端点的请求体是**数组**（一个用户可一次授多个角色），传单个对象会被拒 400。
curl -fsS "${AUTH[@]}" "$BASE/roles/$ROLE" > "$WORK/role.json"
python3 -I - "$WORK" <<'PY'
import json, os, pathlib
work = pathlib.Path(os.environ["WORK"])
role = json.loads((work / "role.json").read_text())
json.dump([role], (work / "grant.json").open("w"))
PY
status="$(curl -sS -o "$WORK/grant.out" -w '%{http_code}' -X POST "${AUTH[@]}" \
  --data-binary @"$WORK/grant.json" "$BASE/users/$user_id/role-mappings/realm")"
if [[ "$status" != "204" ]]; then
  printf 'granting %s to %s failed with HTTP %s: %s\n' \
    "$ROLE" "$USERNAME" "$status" "$(head -c 300 "$WORK/grant.out")" >&2
  exit 1
fi

# 核实：直接授予的角色里有 platform-operator，且组合展开后包含 mfa-required。
# 后者才是"登录会被要求第二因子"的依据，值得单独查一次。
effective="$(curl -fsS "${AUTH[@]}" "$BASE/users/$user_id/role-mappings/realm/composite" \
  | python3 -I -c 'import json,sys; print(" ".join(sorted(r["name"] for r in json.load(sys.stdin))))')"
for required in "$ROLE" mfa-required; do
  if [[ " $effective " != *" $required "* ]]; then
    printf '%s was granted but the account does not effectively hold %s (has: %s)\n' \
      "$USERNAME" "$required" "$effective" >&2
    exit 1
  fi
done

printf 'provisioned %s (%s) with %s\n' "$USERNAME" "$user_id" "$ROLE"
printf '  effective roles: %s\n' "$effective"
printf '  first sign-in: change the password, then enrol TOTP (required actions are set)\n'
printf '  temporary password: %s\n' "$(cat "$WORK/operator-pw")"
printf '  console: %s\n' "${OPERATIONS_CONSOLE_URL:-http://127.0.0.1:18094/}"
printf 'hand this password over out of band; it is temporary and expires at first use\n'
