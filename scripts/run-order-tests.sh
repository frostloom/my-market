#!/usr/bin/env bash
# 在一次性随机 schema 上跑 mall-order 集成测试（本地等价于 CI 的 mall job）。
#
# 为什么需要：R4 起 mall-order 的一批集成测试只接受名字形如
# `market_rmq_order_<32hex>` 的一次性 schema（见 task_6b1_test.go 的
# ownedManagedSchemaName）。它们刻意 t.Fatalf 而不是 t.Skip，防止误写开发/线上库。
# 直接 `go test ./services/mall-order/` 会在门槛上失败，必须经由本脚本或 CI。
#
# 与 CI 的关系：CI 的 mall job 用 scripts/ci-test-schema.sh 建库，本脚本复用同一
# 建库逻辑，差别只有：
#   - 本脚本跑完自己 DROP 掉 schema（CI 的 runner 是一次性的，不需要）
#   - 本脚本记录 -json 日志，便于排查
#   - 本脚本显式固定 TZ=Asia/Shanghai
#
# TZ 为什么必须固定：message_tasks_test.go 与 task_4a_test.go 各有一条用例在
# loc=Local 契约下要求非 UTC 时区（读当前 offset，为 0 就 t.Fatal）。原本靠
# 开发机是 +0800 才通过，在 UTC runner 上必然失败，因此显式固定，不依赖环境。
#
# 用法：
#   bash scripts/run-order-tests.sh                    # 全量
#   bash scripts/run-order-tests.sh 'TestTask6b1.*'    # 只跑匹配的用例
#   TASK_ORDER_RACE=1 bash scripts/run-order-tests.sh  # CGO_ENABLED=1 + -race
#   CI_SCHEMA_DOCKER=1 bash scripts/run-order-tests.sh # 无 mysql 客户端时走 compose 容器
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="$ROOT/deploy/compose/.env"
COMPOSE_FILE="$ROOT/deploy/compose/docker-compose.yml"
LOG_DIR="${TASK_ORDER_LOG_DIR:-$ROOT/.superpowers/sdd/order-tests}"
mkdir -p "$LOG_DIR"

RUN_PATTERN="${1:-}"
if [ -n "$RUN_PATTERN" ] && [ "$#" -gt 1 ]; then
  printf '用法: %s [go test -run 正则]\n' "$0" >&2
  exit 2
fi

RACE="${TASK_ORDER_RACE:-0}"
USE_DOCKER="${CI_SCHEMA_DOCKER:-0}"
HOST="${MYSQL_HOST:-127.0.0.1}"
PORT="${MYSQL_PORT:-3307}"
STAMP="$(date +%Y%m%d-%H%M%S)"
LOG="$LOG_DIR/order-tests-$STAMP.jsonlog"

info() { printf '[....] %s\n' "$1"; }
fail() { printf '[FAIL] %s\n' "$1" >&2; exit 1; }

command -v go >/dev/null 2>&1 || fail "需要 go"
[ -f "$ENV_FILE" ] || fail "缺少 $ENV_FILE"
PW="$(sed -n 's/^MYSQL_ROOT_PASSWORD=//p' "$ENV_FILE" | head -1 | tr -d '\r')"
[ -n "$PW" ] || fail "$ENV_FILE 缺 MYSQL_ROOT_PASSWORD"

# 与 ci-test-schema.sh 同姿势的 SQL 执行（客户端或 compose 容器）。
sql_exec() { # stdin = SQL
  if [ "$USE_DOCKER" = "1" ]; then
    docker compose -f "$COMPOSE_FILE" exec -T -e MYSQL_PWD="$PW" mysql \
      mysql -uroot --default-character-set=utf8mb4 "$@"
  else
    MYSQL_PWD="$PW" mysql -h "$HOST" -P "$PORT" -uroot \
      --default-character-set=utf8mb4 "$@"
  fi
}

# ---------- 1) 建专属 schema ----------
ENV_DUMP="$(mktemp)"
SCHEMA=""
cleanup() {
  local rc=$?
  rm -f "$ENV_DUMP"
  if [ -n "$SCHEMA" ]; then
    sql_exec -e "DROP DATABASE IF EXISTS \`$SCHEMA\`" >/dev/null 2>&1 || true
    printf '[....] 已清理专属 schema %s\n' "$SCHEMA"
  fi
  exit "$rc"
}
trap cleanup EXIT

GITHUB_ENV="$ENV_DUMP" bash "$ROOT/scripts/ci-test-schema.sh" || fail "建库失败"

SCHEMA="$(sed -n 's/^CI_OWNED_SCHEMA=//p' "$ENV_DUMP" | head -1)"
[ -n "$SCHEMA" ] || fail "未能取得 schema 名"

# GITHUB_ENV 用 heredoc 块写多行值：KEY<<MARKER / 值 / MARKER
extract_env_block() {
  awk -v key="$1" '
    index($0, key "<<") == 1 { grab = 1; next }
    grab && /^__CI_SCHEMA/ { exit }
    grab { print }
  ' "$ENV_DUMP"
}
MARKET_DSN="$(extract_env_block MARKET_MYSQL_DSN)"
SECKILL_DSN="$(extract_env_block SECKILL_TEST_MYSQL_DSN)"
[ -n "$MARKET_DSN" ] || fail "未能取得 MARKET_MYSQL_DSN"
[ -n "$SECKILL_DSN" ] || fail "未能取得 SECKILL_TEST_MYSQL_DSN"

# ---------- 2) 跑测试 ----------
export MARKET_MYSQL_DSN="$MARKET_DSN"
export SECKILL_TEST_MYSQL_DSN="$SECKILL_DSN"
export R4_TEST_MYSQL_ADDR="$HOST:$PORT"
export R4_TEST_REDIS_ADDR="${R4_TEST_REDIS_ADDR:-127.0.0.1:6381}"
export TZ=Asia/Shanghai

CMD=(go test -count=1 -json ./services/mall-order -timeout=5m)
if [ "$RACE" = "1" ]; then
  export CGO_ENABLED=1
  CMD=(go test -count=1 -race -json ./services/mall-order -timeout=10m)
else
  export CGO_ENABLED=0
fi
if [ -n "$RUN_PATTERN" ]; then
  CMD+=(-run "$RUN_PATTERN")
fi

info "schema=$SCHEMA TZ=$TZ CGO_ENABLED=$CGO_ENABLED"
info "日志：$LOG"

set +e
"${CMD[@]}" > "$LOG" 2>&1
RC=$?
set -e

printf '%s\n' "TASK_ORDER_TEST_EXIT=$RC"
# 只回显失败用例，避免 -json 全量刷屏。
grep -o '"Action":"fail","Package":"[^"]*","Test":"[^"]*"' "$LOG" | sed 's/.*"Test":"\([^"]*\)"/  FAIL \1/' || true
if [ "$RC" -ne 0 ]; then
  printf '\n失败详情（末 40 行）：\n' >&2
  tail -40 "$LOG" >&2
fi

exit "$RC"
