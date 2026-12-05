#!/usr/bin/env bash
# 本地 Keycloak：起服务、等健康、导入 realm、打印 OIDC 发现地址。
#
# 这个脚本不做任何"创建管理员"之外的事：realm 由 my-market-realm.json 导入，
# 用户由开发者自己按需创建。没有默认密码，也没有预置测试用户——
# 预置用户会在仓库里留下一个可登录的凭据。
#
# 用法：
#   KC_BOOTSTRAP_ADMIN_PASSWORD=... bash scripts/dev/seed-keycloak.sh
#   bash scripts/dev/seed-keycloak.sh down
#
# `down` 不需要管理员密码，但 compose 会解析整个文件，所以脚本自己提供占位值；
# 直接调 `docker compose down` 会因为 compose.yml 里的 `:?` 校验而失败。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
COMPOSE="$ROOT/deploy/keycloak/compose.yml"
PROJECT=my-market-keycloak-test
REALM=my-market

compose() {
  # 只给 down/ps 用：密码在起服务时由 Keycloak 校验，这里只需要让插值通过。
  KC_BOOTSTRAP_ADMIN_PASSWORD="${KC_BOOTSTRAP_ADMIN_PASSWORD:-unused-for-this-subcommand}" \
    docker compose -p "$PROJECT" -f "$COMPOSE" "$@"
}

if [[ "${1:-up}" == "down" ]]; then
  compose down -v
  exit 0
fi

if [[ -z "${KC_BOOTSTRAP_ADMIN_PASSWORD:-}" ]]; then
  printf 'set KC_BOOTSTRAP_ADMIN_PASSWORD before running this script\n' >&2
  exit 2
fi

compose up -d

printf 'waiting for Keycloak to become ready'
for _ in $(seq 1 60); do
  # 探发现端点而不是 /health：管理端口 9000 不发布到宿主机，而发现端点
  # 能同时证明"服务起来了"和"realm 导入成功"。
  if curl -fsS "http://127.0.0.1:8080/realms/$REALM/.well-known/openid-configuration" >/dev/null 2>&1; then
    printf '\n'
    break
  fi
  printf '.'
  sleep 2
done

if ! curl -fsS "http://127.0.0.1:8080/realms/$REALM/.well-known/openid-configuration" >/dev/null 2>&1; then
  printf '\nKeycloak did not become ready; check: docker compose -p %s logs keycloak\n' "$PROJECT" >&2
  exit 1
fi

printf '\nrealm %s is imported. Discovery:\n' "$REALM"
printf '  http://127.0.0.1:8080/realms/%s/.well-known/openid-configuration\n' "$REALM"

# compose 只在配置变化时重建容器；管理员密码是运行时环境变量，改密码不会让
# 配置变化，于是 `up -d` 会继续用旧密码，而脚本打印的是新密码。这里显式验证，
# 免得后面每一条 Admin API 调用都莫名 401。
admin_status="$(printf 'grant_type=password&client_id=admin-cli&username=admin&password=%s' \
  "$KC_BOOTSTRAP_ADMIN_PASSWORD" \
  | curl -sS -o /dev/null -w '%{http_code}' -X POST --data-binary @- \
      "http://127.0.0.1:8080/realms/master/protocol/openid-connect/token")"
if [[ "$admin_status" != "200" ]]; then
  printf '\nThe running container was started with a different admin password\n' >&2
  printf '(HTTP %s from the master realm token endpoint). Recreate it:\n' "$admin_status" >&2
  printf '  bash scripts/dev/seed-keycloak.sh down\n' >&2
  exit 1
fi

printf '\nStop and remove all local state:\n'
printf '  bash scripts/dev/seed-keycloak.sh down\n'
