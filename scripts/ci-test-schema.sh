#!/usr/bin/env bash
# CI/本地测试专用：创建一次性随机 schema 并注入 MARKET_MYSQL_DSN。
#
# 为什么需要：R4 起 mall-order 的一批集成测试（task_6b1/task_6b2a/task_7b/task_4a/
# message_outbox/provider_refund/task_9b2b 等，约 178 个用例）刻意拒绝在普通
# `market` 库上运行——它们直接 t.Fatalf，而不是 t.Skip，以防误写线上/开发库。
# 这些测试只接受名字形如 `market_rmq_order_<32hex>` 或 `market_delivery_<32hex>`
# 的一次性 schema（见 services/mall-order/task_6b1_test.go 的 ownedManagedSchemaName）。
#
# 本脚本负责把这样的 schema 建出来、灌好种子，并把 DSN 导出给后续 `go test`：
#   1) 生成随机 schema 名 market_rmq_order_<32hex>
#   2) 逐字执行 docs/spec/db-schema.sql（仅替换库名，DDL 内容不改）
#   3) 灌 scripts/seed-plans.sql（ai_gateway.plans，goods 301 跨库引用它）
#   4) 灌 scripts/seed-goods.sql（44 商品锚点，仅替换 USE 库名）
#   5) 导出 MARKET_MYSQL_DSN / SECKILL_TEST_MYSQL_DSN；在 GitHub Actions 里写 $GITHUB_ENV
#
# 用法：
#   bash scripts/ci-test-schema.sh                 # 用 mysql 客户端连 127.0.0.1:3307
#   MYSQL_HOST=... MYSQL_PORT=... bash ...         # 换地址
#   CI_SCHEMA_DOCKER=1 bash scripts/ci-test-schema.sh   # 本地无 mysql 客户端时走 compose 容器
#
# 凭据：MYSQL_ROOT_PASSWORD 环境变量优先，否则只从 deploy/compose/.env 读；
# 经 MYSQL_PWD 传入，不进 argv、不打印。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="$ROOT/deploy/compose/.env"
SCHEMA_FILE="$ROOT/docs/spec/db-schema.sql"
SEED_PLANS="$ROOT/scripts/seed-plans.sql"
SEED_GOODS="$ROOT/scripts/seed-goods.sql"
COMPOSE_FILE="$ROOT/deploy/compose/docker-compose.yml"

HOST="${MYSQL_HOST:-127.0.0.1}"
PORT="${MYSQL_PORT:-3307}"

info() { printf '[....] %s\n' "$1"; }
fail() { printf '[FAIL] %s\n' "$1" >&2; exit 1; }

# ---------- 凭据 ----------
PW="${MYSQL_ROOT_PASSWORD:-}"
if [ -z "$PW" ]; then
  [ -f "$ENV_FILE" ] || fail "缺少 $ENV_FILE，且未设置 MYSQL_ROOT_PASSWORD"
  PW="$(sed -n 's/^MYSQL_ROOT_PASSWORD=//p' "$ENV_FILE" | head -1 | tr -d '\r')"
fi
[ -n "$PW" ] || fail "MYSQL_ROOT_PASSWORD 为空"

[ -f "$SCHEMA_FILE" ] || fail "缺少 $SCHEMA_FILE"
[ -f "$SEED_PLANS" ] || fail "缺少 $SEED_PLANS"
[ -f "$SEED_GOODS" ] || fail "缺少 $SEED_GOODS"

command -v openssl >/dev/null 2>&1 || fail "需要 openssl 生成随机 schema 名"

# ---------- SQL 执行（CI 用 mysql 客户端；本地无客户端时走 compose 容器） ----------
sql_run() { # stdin = SQL
  if [ "${CI_SCHEMA_DOCKER:-0}" = "1" ]; then
    docker compose -f "$COMPOSE_FILE" exec -T -e MYSQL_PWD="$PW" mysql \
      mysql -uroot --default-character-set=utf8mb4 "$@"
  else
    MYSQL_PWD="$PW" mysql -h "$HOST" -P "$PORT" -uroot \
      --default-character-set=utf8mb4 "$@"
  fi
}

sql_query() { sql_run -N -B -e "$1"; }

sql_query "SELECT 1" >/dev/null 2>&1 || fail "MySQL 不可达（${HOST}:${PORT}）或凭据不符"
info "MySQL 可达（${HOST}:${PORT}）"

# ---------- 1) 随机 schema 名 ----------
SCHEMA="market_rmq_order_$(openssl rand -hex 16)"
case "$SCHEMA" in
  market_rmq_order_*) : ;;
  *) fail "生成的 schema 名不合规: $SCHEMA" ;;
esac
info "目标 schema: $SCHEMA"

cleanup() {
  # 失败也要清掉，避免残留一次性库
  sql_run -e "DROP DATABASE IF EXISTS \`$SCHEMA\`" >/dev/null 2>&1 || true
}
trap 'rc=$?; if [ "$rc" -ne 0 ]; then cleanup; fi' EXIT

# ---------- 2) 逐字执行 db-schema.sql（只换库名） ----------
# db-schema.sql 里 CREATE DATABASE 与 USE 各出现恰好一次，替换失败即报错。
DDL_TMP="$(mktemp)"
trap 'rc=$?; rm -f "$DDL_TMP"; if [ "$rc" -ne 0 ]; then cleanup; fi' EXIT
sed -e "s/CREATE DATABASE IF NOT EXISTS \`market\`/CREATE DATABASE IF NOT EXISTS \`$SCHEMA\`/" \
    -e "s/^USE \`market\`;/USE \`$SCHEMA\`;/" \
    "$SCHEMA_FILE" > "$DDL_TMP"
grep -q "\`$SCHEMA\`" "$DDL_TMP" || fail "ddl 库名替换失败"
if grep -q '^USE `market`;' "$DDL_TMP"; then fail "ddl 仍残留 USE market"; fi

sql_run < "$DDL_TMP" || fail "db-schema.sql 执行失败"
tables="$(sql_query "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='$SCHEMA'")"
[ "$tables" = "22" ] || fail "schema 表数=$tables（期望 22）"
info "DDL 完成：$tables 张表"

# ---------- 3) 种子：ai_gateway.plans（goods 301 跨库引用） ----------
sql_run < "$SEED_PLANS" >/dev/null || fail "seed-plans.sql 执行失败"
plans="$(sql_query "SELECT COUNT(*) FROM ai_gateway.plans WHERE name='月度·标准' AND status=0")"
[ "$plans" -ge 1 ] || fail "ai_gateway.plans 缺「月度·标准」在售套餐"
info "ai_gateway.plans 种子就绪"

# ---------- 4) 种子：goods（只换 USE 库名） ----------
SEED_TMP="$(mktemp)"
sed -e "s/^USE \`market\`;/USE \`$SCHEMA\`;/" "$SEED_GOODS" > "$SEED_TMP"
grep -q "^USE \`$SCHEMA\`;" "$SEED_TMP" || fail "seed-goods 库名替换失败"
if grep -q '^USE `market`;' "$SEED_TMP"; then fail "seed-goods 仍残留 USE market"; fi

sql_run < "$SEED_TMP" >/dev/null || { rm -f "$SEED_TMP"; fail "seed-goods.sql 执行失败"; }
rm -f "$SEED_TMP"
goods="$(sql_query "SELECT COUNT(*) FROM \`$SCHEMA\`.goods")"
[ "$goods" = "44" ] || fail "goods=$goods（期望 44）"
info "goods 种子就绪：$goods 条"

# ---------- 5) 导出 DSN ----------
# MARKET_MYSQL_DSN       —— 测试主连接，指向专属 schema（ownedManagedStore 校验库名）
# SECKILL_TEST_MYSQL_DSN —— 管理连接（无库名），供旧布局 fixture 自建临时库
DSN="root:$PW@tcp($HOST:$PORT)/$SCHEMA?charset=utf8mb4&parseTime=true&loc=Local"
ADMIN_DSN="root:$PW@tcp($HOST:$PORT)/?parseTime=true"

export MARKET_MYSQL_DSN="$DSN"
export SECKILL_TEST_MYSQL_DSN="$ADMIN_DSN"

if [ -n "${GITHUB_ENV:-}" ]; then
  # 多行 heredoc 写法，避免凭据出现在日志里
  {
    echo "MARKET_MYSQL_DSN<<__CI_SCHEMA_DSN__"
    echo "$DSN"
    echo "__CI_SCHEMA_DSN__"
    echo "SECKILL_TEST_MYSQL_DSN<<__CI_SCHEMA_ADMIN_DSN__"
    echo "$ADMIN_DSN"
    echo "__CI_SCHEMA_ADMIN_DSN__"
    echo "CI_OWNED_SCHEMA=$SCHEMA"
  } >> "$GITHUB_ENV"
  info "已写入 \$GITHUB_ENV（schema=${SCHEMA}）"
else
  info "导出（不打印 DSN 本体）："
  printf '  export MARKET_MYSQL_DSN=<owned schema %s>\n' "$SCHEMA"
  printf '  export SECKILL_TEST_MYSQL_DSN=<admin>\n'
  printf '  # 用完清理：\n'
  printf '  #   mysql -h %s -P %s -uroot -p -e "DROP DATABASE IF EXISTS \\`%s\\`"\n' "$HOST" "$PORT" "$SCHEMA"
fi

printf '[PASS] owned schema ready: %s\n' "$SCHEMA"
