#!/usr/bin/env bash
# Apply authoritative market DDL only to an empty database. Verified nine-table
# layouts receive additive alter-004; verified ten-table layouts are a no-op.
# Partial/incompatible layouts fail before writes. Never replay full CREATE TABLE
# statements on an existing database. Credentials stay in MYSQL_PWD, not argv.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="$ROOT/deploy/compose/.env"
SCHEMA_FILE="$ROOT/docs/spec/db-schema.sql"
ALTER_FILE="$ROOT/scripts/alter-004-seckill-outbox.sql"
EXPECTED_TABLES=10
DC=(docker compose -f "$ROOT/deploy/compose/docker-compose.yml")

pass() { printf '[PASS] %s\n' "$1"; }
info() { printf '[....] %s\n' "$1"; }
fail() { printf '[FAIL] %s\n' "$1" >&2; exit 1; }

[ -f "$ENV_FILE" ] || fail "缺少 deploy/compose/.env"
# Read the single credential without executing the env file or printing it.
MYSQL_ROOT_PASSWORD=""
while IFS= read -r line || [ -n "$line" ]; do
  case "$line" in MYSQL_ROOT_PASSWORD=*) MYSQL_ROOT_PASSWORD="${line#MYSQL_ROOT_PASSWORD=}"; MYSQL_ROOT_PASSWORD="${MYSQL_ROOT_PASSWORD%$'\r'}"; break;; esac
done < "$ENV_FILE"
[ -n "$MYSQL_ROOT_PASSWORD" ] || fail '.env 缺 MYSQL_ROOT_PASSWORD'
[ -f "$SCHEMA_FILE" ] && [ -f "$ALTER_FILE" ] || fail '缺少 schema 或 alter-004'
command -v docker >/dev/null 2>&1 || fail '需要 docker'

mcysql() {
  "${DC[@]}" exec -T -e MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql \
    mysql -uroot --default-character-set=utf8mb4 "$@"
}
sql() { mcysql -N -B -e "$1"; }

sql 'SELECT 1' >/dev/null || fail 'MySQL 不可达或凭据不符'
pass 'MySQL 可达（compose 服务 mysql / 宿主 3307）'

# Compare ordered column types/nullability/defaults/extras and complete indexes,
# not just table counts. Baseline signatures follow authoritative db-schema.sql.
# Comments are intentionally excluded (frozen historical comments may differ).
verify_layout() {
  local count="$1" table columns indexes valid
  while IFS='|' read -r table columns indexes; do
    [ "$count" != 9 ] || [ "$table" != seckill_outbox ] || continue
    valid="$(sql "SET SESSION group_concat_max_len=16384; SELECT (
      (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market' AND table_name='$table' AND table_type='BASE TABLE' AND engine='InnoDB' AND table_collation='utf8mb4_0900_ai_ci')=1
      AND (SELECT GROUP_CONCAT(CONCAT(column_name,':',LOWER(column_type),':',is_nullable,':',COALESCE(LOWER(column_default),'<NULL>'),':',LOWER(extra)) ORDER BY ordinal_position SEPARATOR ',') FROM information_schema.columns WHERE table_schema='market' AND table_name='$table')='$columns'
      AND (SELECT GROUP_CONCAT(CONCAT(index_name,':',non_unique,':',seq_in_index,':',column_name) ORDER BY BINARY index_name,seq_in_index SEPARATOR ',') FROM information_schema.statistics WHERE table_schema='market' AND table_name='$table')='$indexes'
      AND (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema='market' AND table_name='$table' AND (sub_part IS NOT NULL OR index_type<>'BTREE' OR is_visible<>'YES'))=0
    )")" || fail "校验 $table 的 SQL 失败"
    [ "$valid" = 1 ] || fail "不兼容的 market.$table 布局；未执行迁移"
  done <<'LAYOUT'
categories|id:bigint unsigned:NO:<NULL>:auto_increment,name:varchar(32):NO:<NULL>:,sort:int:NO:0:,status:tinyint:NO:1:,created_at:datetime(3):NO:current_timestamp(3):default_generated,updated_at:datetime(3):NO:current_timestamp(3):default_generated on update current_timestamp(3)|PRIMARY:0:1:id,uk_name:0:1:name
goods|id:bigint unsigned:NO:<NULL>:auto_increment,type:tinyint:NO:<NULL>:,category_id:bigint unsigned:NO:<NULL>:,name:varchar(128):NO:<NULL>:,subtitle:varchar(255):NO::,price_cent:bigint:NO:<NULL>:,orig_price_cent:bigint:NO:0:,face_value_cent:bigint:NO:0:,bonus_cent:bigint:NO:0:,image_url:varchar(512):NO::,detail:mediumtext:YES:<NULL>:,stock:int:NO:0:,limited:tinyint:NO:0:,ref_plan_id:bigint unsigned:NO:0:,on_sale:tinyint:NO:1:,created_at:datetime(3):NO:current_timestamp(3):default_generated,updated_at:datetime(3):NO:current_timestamp(3):default_generated on update current_timestamp(3)|PRIMARY:0:1:id,idx_category:1:1:category_id,idx_category:1:2:id,idx_on_sale_created:1:1:on_sale,idx_on_sale_created:1:2:created_at,idx_on_sale_created:1:3:id,idx_type_sale:1:1:type,idx_type_sale:1:2:on_sale
cart_items|id:bigint unsigned:NO:<NULL>:auto_increment,tenant_id:bigint unsigned:NO:<NULL>:,goods_id:bigint unsigned:NO:<NULL>:,qty:int:NO:1:,created_at:datetime(3):NO:current_timestamp(3):default_generated,updated_at:datetime(3):NO:current_timestamp(3):default_generated on update current_timestamp(3)|PRIMARY:0:1:id,idx_tenant:1:1:tenant_id,uk_tenant_goods:0:1:tenant_id,uk_tenant_goods:0:2:goods_id
mall_orders|id:bigint unsigned:NO:<NULL>:auto_increment,order_no:char(21):NO:<NULL>:,tenant_id:bigint unsigned:NO:<NULL>:,status:tinyint:NO:<NULL>:,amount_cent:bigint:NO:<NULL>:,idem_key:varchar(64):NO:<NULL>:,kind:tinyint:NO:<NULL>:,closed_reason:tinyint:NO:0:,paid_at:datetime(3):YES:<NULL>:,fulfilled_at:datetime(3):YES:<NULL>:,closed_at:datetime(3):YES:<NULL>:,created_at:datetime(3):NO:current_timestamp(3):default_generated,updated_at:datetime(3):NO:current_timestamp(3):default_generated on update current_timestamp(3)|PRIMARY:0:1:id,idx_status_created:1:1:status,idx_status_created:1:2:created_at,idx_tenant_list:1:1:tenant_id,idx_tenant_list:1:2:id,uk_order_no:0:1:order_no,uk_tenant_idem:0:1:tenant_id,uk_tenant_idem:0:2:idem_key
mall_order_items|id:bigint unsigned:NO:<NULL>:auto_increment,order_id:bigint unsigned:NO:<NULL>:,order_no:char(21):NO:<NULL>:,line_no:int:NO:<NULL>:,type:tinyint:NO:<NULL>:,goods_id:bigint unsigned:NO:<NULL>:,qty:int:NO:<NULL>:,price_snapshot_cent:bigint:NO:<NULL>:,face_value_cent:bigint:NO:0:,bonus_cent:bigint:NO:0:,ref_plan_id:bigint unsigned:NO:0:,created_at:datetime(3):NO:current_timestamp(3):default_generated|PRIMARY:0:1:id,idx_order_no:1:1:order_no,uk_order_line:0:1:order_id,uk_order_line:0:2:line_no
payment_records|id:bigint unsigned:NO:<NULL>:auto_increment,order_no:char(21):NO:<NULL>:,provider:varchar(16):NO:<NULL>:,provider_trade_no:varchar(128):NO::,status:tinyint:NO:<NULL>:,amount_cent:bigint:NO:<NULL>:,callback_payload:json:YES:<NULL>:,signature_verified:tinyint:NO:0:,created_at:datetime(3):NO:current_timestamp(3):default_generated,updated_at:datetime(3):NO:current_timestamp(3):default_generated on update current_timestamp(3)|PRIMARY:0:1:id,idx_provider_trade:1:1:provider_trade_no,uk_order_provider_trade:0:1:order_no,uk_order_provider_trade:0:2:provider,uk_order_provider_trade:0:3:provider_trade_no
fulfillment_tasks|id:bigint unsigned:NO:<NULL>:auto_increment,order_no:char(21):NO:<NULL>:,line_no:int:NO:<NULL>:,task_type:tinyint:NO:<NULL>:,status:tinyint:NO:1:,retry_count:int:NO:0:,last_error:varchar(512):NO::,next_run_at:datetime(3):NO:current_timestamp(3):default_generated,created_at:datetime(3):NO:current_timestamp(3):default_generated,updated_at:datetime(3):NO:current_timestamp(3):default_generated on update current_timestamp(3)|PRIMARY:0:1:id,idx_status_next:1:1:status,idx_status_next:1:2:next_run_at,uk_order_line:0:1:order_no,uk_order_line:0:2:line_no
seckill_activities|id:bigint unsigned:NO:<NULL>:auto_increment,goods_id:bigint unsigned:NO:<NULL>:,seckill_price_cent:bigint:NO:<NULL>:,total_stock:int:NO:<NULL>:,sold_stock:int:NO:0:,redis_key:varchar(128):NO::,start_at:datetime(3):NO:<NULL>:,end_at:datetime(3):NO:<NULL>:,status:tinyint:NO:1:,created_at:datetime(3):NO:current_timestamp(3):default_generated|PRIMARY:0:1:id,idx_goods:1:1:goods_id,idx_status_window:1:1:status,idx_status_window:1:2:start_at,idx_status_window:1:3:end_at
seckill_orders|id:bigint unsigned:NO:<NULL>:auto_increment,voucher_no:char(21):NO:<NULL>:,activity_id:bigint unsigned:NO:<NULL>:,tenant_id:bigint unsigned:NO:<NULL>:,status:tinyint:NO:1:,created_at:datetime(3):NO:current_timestamp(3):default_generated,updated_at:datetime(3):NO:current_timestamp(3):default_generated on update current_timestamp(3)|PRIMARY:0:1:id,idx_status_created:1:1:status,idx_status_created:1:2:created_at,uk_activity_tenant:0:1:activity_id,uk_activity_tenant:0:2:tenant_id,uk_voucher:0:1:voucher_no
seckill_outbox|id:bigint unsigned:NO:<NULL>:auto_increment,voucher_no:char(21):NO:<NULL>:,kind:tinyint:NO:<NULL>:,payload:json:NO:<NULL>:,status:tinyint:NO:1:,retry_count:int:NO:0:,last_error:varchar(512):NO::,next_run_at:datetime(3):NO:current_timestamp(3):default_generated,created_at:datetime(3):NO:current_timestamp(3):default_generated,updated_at:datetime(3):NO:current_timestamp(3):default_generated on update current_timestamp(3)|PRIMARY:0:1:id,idx_status_next:1:1:status,idx_status_next:1:2:next_run_at,uk_voucher_kind:0:1:voucher_no,uk_voucher_kind:0:2:kind
LAYOUT
  valid="$(sql "SELECT COUNT(*)=1 FROM information_schema.check_constraints c JOIN information_schema.table_constraints t USING (constraint_schema,constraint_name) WHERE t.table_schema='market' AND t.table_name='cart_items' AND t.constraint_name='chk_qty' AND t.enforced='YES' AND REPLACE(c.check_clause,' ','')='(\`qty\`between1and99)'")" || fail '校验 chk_qty 的 SQL 失败'
  [ "$valid" = 1 ] || fail '不兼容的 cart_items.chk_qty'
}

# CREATE DATABASE IF NOT EXISTS leaves existing defaults untouched, and new
# tables inherit them. Reject incompatible defaults before either write route;
# an absent schema is safe because the authoritative preamble establishes them.
# Do not implicitly ALTER an existing database to repair its defaults.
verify_database_defaults() {
  local valid
  valid="$(sql "SELECT NOT EXISTS (SELECT 1 FROM information_schema.schemata WHERE schema_name='market' AND (default_character_set_name<>'utf8mb4' OR default_collation_name<>'utf8mb4_0900_ai_ci'))")" || fail '读取数据库默认字符集/排序规则失败'
  [ "$valid" = 1 ] || fail '不兼容的 market 数据库默认字符集/排序规则；未执行任何 DDL'
}

# Nine means precisely the baseline, not any arbitrary nine tables.
tables_now="$(sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market'")" || fail '读取表数失败'
case "$tables_now" in
  0)
    verify_database_defaults
    info '空库：逐字应用 docs/spec/db-schema.sql'
    mcysql < "$SCHEMA_FILE" || fail 'db-schema.sql 执行失败'
    ;;
  9)
    verify_database_defaults
    verify_layout 9
    info '九表基线：只应用 additive alter-004-seckill-outbox.sql'
    mcysql market < "$ALTER_FILE" || fail 'alter-004 执行失败'
    ;;
  10)
    verify_layout 10
    info 'market 库已有 10 张经校验的表（幂等 no-op）'
    ;;
  *) fail "部分或未知布局：market 表数=${tables_now}；未执行任何 DDL";;
esac

tables="$(sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market'")" || fail '复核表数失败'
[ "$tables" = "$EXPECTED_TABLES" ] || fail "market 表数=${tables}（期望 ${EXPECTED_TABLES}）"
verify_layout 10
pass "market 表数=${tables}；布局符合权威 DDL"
cats="$(sql 'SELECT COUNT(*) FROM market.categories')" || fail '复核品类失败'
[ "$cats" = 6 ] || fail "categories=${cats}（期望 6）"
pass 'categories=6'
names="$(sql 'SELECT GROUP_CONCAT(name ORDER BY sort) FROM market.categories')" || fail '读取品类名称失败'
info "品类：$names"
printf 'SCHEMA APPLY: PASS\n'
