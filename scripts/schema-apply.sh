#!/usr/bin/env bash
# Verified old nine/ten/fourteen/sixteen/eighteen/twenty/twenty-one-table layouts
# receive additive migrations. New twenty-two-table layouts are a no-op; partial
# or incompatible layouts fail before any writes. Never replay full CREATE TABLE
# on an existing database.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="$ROOT/deploy/compose/.env"
SCHEMA_FILE="$ROOT/docs/spec/db-schema.sql"
ALTER_FILE="$ROOT/scripts/alter-004-seckill-outbox.sql"
TASK_ALTER_FILE="$ROOT/scripts/alter-005-mall-message-tasks.sql"
EXECUTION_ALTER_FILE="$ROOT/scripts/alter-006-order-task-execution.sql"
PROMOTION_ALTER_FILE="$ROOT/scripts/alter-007-goods-promotion.sql"
QUOTE_ALTER_FILE="$ROOT/scripts/alter-008-order-quotes.sql"
LEASE_ALTER_FILE="$ROOT/scripts/alter-009-seckill-create-lease.sql"
REFUND_ALTER_FILE="$ROOT/scripts/alter-010-provider-refunds.sql"
PROMOTION_DEADLINE_ALTER_FILE="$ROOT/scripts/alter-011-promotion-deadlines.sql"
CUTOVER_ALTER_FILE="$ROOT/scripts/alter-012-legacy-cutovers.sql"
EXPECTED_TABLES=22
DC=(docker compose -f "$ROOT/deploy/compose/docker-compose.yml")

pass() { printf '[PASS] %s\n' "$1"; }
info() { printf '[....] %s\n' "$1"; }
fail() { printf '[FAIL] %s\n' "$1" >&2; exit 1; }

PRIVATE=false
case "$#" in
  0) ;;
  1) [ "$1" = --private ] || fail '未知参数；未连接任何实例'; PRIVATE=true;;
  *) fail '未知参数；未连接任何实例';;
esac
MYSQL_ROOT_PASSWORD=""
if [ "$PRIVATE" = true ]; then
  ENV_FILE="$ROOT/deploy/compose/.env.r4-verify"
  DC=(docker compose --env-file "$ENV_FILE" -p my-market-r4-verify --project-directory "$ROOT/deploy/compose" -f "$ROOT/deploy/compose/docker-compose.r4-verify.yml")
  # Read-only full project/container/volume/port/env/SQL/Redis checks precede
  # every SQL layout probe and all DDL. Never read the original .env here.
  python3 "$ROOT/scripts/r4_verify_deploy.py" || fail '私有所有权验证失败；未执行任何 DDL'
else
  [ -f "$ENV_FILE" ] || fail "缺少 deploy/compose/.env"
  # Preserve the original default route and its single credential parsing.
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in MYSQL_ROOT_PASSWORD=*) MYSQL_ROOT_PASSWORD="${line#MYSQL_ROOT_PASSWORD=}"; MYSQL_ROOT_PASSWORD="${MYSQL_ROOT_PASSWORD%$'\r'}"; break;; esac
  done < "$ENV_FILE"
  [ -n "$MYSQL_ROOT_PASSWORD" ] || fail '.env 缺 MYSQL_ROOT_PASSWORD'
fi
[ -f "$SCHEMA_FILE" ] && [ -f "$ALTER_FILE" ] && [ -f "$TASK_ALTER_FILE" ] && [ -f "$EXECUTION_ALTER_FILE" ] && [ -f "$PROMOTION_ALTER_FILE" ] && [ -f "$QUOTE_ALTER_FILE" ] && [ -f "$LEASE_ALTER_FILE" ] && [ -f "$REFUND_ALTER_FILE" ] && [ -f "$PROMOTION_DEADLINE_ALTER_FILE" ] && [ -f "$CUTOVER_ALTER_FILE" ] || fail '缺少 schema 或增量迁移'
command -v docker >/dev/null 2>&1 || fail '需要 docker'

mcysql() {
  if [ "$PRIVATE" = true ]; then
    # Password remains inside the owned container, never in host argv/env.
    "${DC[@]}" exec -T mysql sh -c \
      'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec mysql -uroot --default-character-set=utf8mb4 "$@"' sh "$@"
  else
    "${DC[@]}" exec -T -e MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql \
      mysql -uroot --default-character-set=utf8mb4 "$@"
  fi
}
sql() { mcysql -N -B -e "$1"; }

sql 'SELECT 1' >/dev/null || fail 'MySQL 不可达或凭据不符'
if [ "$PRIVATE" = true ]; then
  pass 'MySQL 可达（已验证私有 compose 服务 mysql）'
  # The existing private market is additive-only, never bootstrap/replay it.
  private_count="$(sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market'")" || fail '读取私有表数失败'
  case "$private_count" in 20|21|22) ;; *) fail '私有 market 必须为完整20/21/22表候选布局；未执行任何 DDL';; esac
else
  pass 'MySQL 可达（compose 服务 mysql / 宿主 3307）'
fi

# Compare ordered column types/nullability/defaults/extras and complete indexes,
# not just table counts. Baseline signatures follow authoritative db-schema.sql.
# Comments are intentionally excluded (frozen historical comments may differ).
verify_layout() {
  local count="$1" table columns indexes valid
  while IFS='|' read -r table columns indexes; do
    case "$table" in mall_message_outbox|mall_deadline_tasks|mall_failed_messages|mall_task_audits) [ "$count" -ge 14 ] || continue;; esac
    case "$table" in mall_inventory_allocations|mall_inventory_returns) [ "$promotion_layout" = new ] || continue;; esac
    case "$table" in mall_order_origins|mall_order_quotes) [ "$quote_layout" = new ] || continue;; esac
    case "$table" in mall_provider_refunds|mall_mock_provider_refunds) [ "$refund_layout" = new ] || continue;; esac
    case "$table" in mall_promotion_deadlines) [ "$deadline_layout" = new ] || continue;; esac
    case "$table" in mall_legacy_cutovers) [ "$cutover_layout" = new ] || continue;; esac
    if [ "$quote_layout" = new ]; then
      case "$table" in
        mall_orders) columns="$columns,current_quote_version:bigint unsigned:NO:0:";;
        payment_records) columns="$columns,quote_version:bigint unsigned:NO:0:";;
      esac
    fi
    if [ "$promotion_layout" = new ]; then
      case "$table" in
        goods) columns="$columns,sale_mode:tinyint:NO:0:,sale_mode_version:bigint unsigned:NO:0:,active_promotion_id:bigint unsigned:NO:0:";;
        seckill_activities) columns="$columns,policy_version:int unsigned:NO:0:,promotion_version:bigint unsigned:NO:0:,ordinary_price_cent:bigint:NO:0:,effective_deadline_ms:bigint:NO:0:,stop_at_ms:bigint:NO:0:,promotion_state:tinyint:NO:0:,allocation_id:bigint unsigned:NO:0:,allocation_source:varchar(32):NO:legacy_independent:";;
      esac
    fi
    if [ "$lease_layout" = new ]; then
      case "$table" in
        seckill_outbox)
          columns="$columns,generation:bigint unsigned:NO:0:,lease_owner:varchar(64):NO::,lease_until:bigint:NO:0:,dependency_attempts:bigint unsigned:NO:0:"
          indexes="${indexes/PRIMARY:0:1:id,/PRIMARY:0:1:id,idx_lease_generation:1:1:lease_until,idx_lease_generation:1:2:generation,}"
          ;;
      esac
    fi
    [ "$count" != 9 ] || [ "$table" != seckill_outbox ] || continue
    # Keep the original ten-table descriptor verbatim; derive only this table's
    # final additive descriptor after determining whether all five columns exist.
    if [ "$table" = fulfillment_tasks ] && [ "$execution_layout" = new ]; then
      columns="$columns,generation:bigint unsigned:NO:0:,lease_owner:varchar(64):NO::,lease_until:bigint:NO:0:,effect_state:tinyint:NO:0:,dependency_attempts:bigint unsigned:NO:0:,execution_payload:longblob:NO:<EMPTY_BLOB>:default_generated"
      indexes="${indexes/PRIMARY:0:1:id,/PRIMARY:0:1:id,idx_lease_generation:1:1:lease_until,idx_lease_generation:1:2:generation,}"
    fi
    valid="$(sql "SET SESSION group_concat_max_len=16384; SELECT (
      (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market' AND table_name='$table' AND table_type='BASE TABLE' AND engine='InnoDB' AND table_collation='utf8mb4_0900_ai_ci')=1
      AND (SELECT GROUP_CONCAT(CONCAT(column_name,':',LOWER(column_type),':',is_nullable,':',COALESCE(IF(column_name='execution_payload' AND column_default=CONCAT('_utf8mb4',CHAR(92),CHAR(39),CHAR(92),CHAR(39)),'<EMPTY_BLOB>',LOWER(column_default)),'<NULL>'),':',LOWER(extra)) ORDER BY ordinal_position SEPARATOR ',') FROM information_schema.columns WHERE table_schema='market' AND table_name='$table')='$columns'
      AND (SELECT GROUP_CONCAT(CONCAT(index_name,':',non_unique,':',seq_in_index,':',column_name) ORDER BY BINARY index_name,seq_in_index SEPARATOR ',') FROM information_schema.statistics WHERE table_schema='market' AND table_name='$table')='$indexes'
      AND (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema='market' AND table_name='$table' AND table_name IN ('mall_message_outbox','mall_deadline_tasks','mall_failed_messages','mall_task_audits') AND data_type='varchar' AND ((column_name IN ('last_error','operator','reason','error') AND (character_set_name<>'utf8mb4' OR collation_name<>'utf8mb4_0900_ai_ci')) OR (column_name NOT IN ('last_error','operator','reason','error') AND (character_set_name<>'ascii' OR collation_name<>'ascii_bin'))))=0
      AND (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema='market' AND table_name='$table' AND ((table_name='fulfillment_tasks' AND column_name='lease_owner') OR (table_name='seckill_outbox' AND column_name='lease_owner')) AND (character_set_name<>'ascii' OR collation_name<>'ascii_bin'))=0
      AND (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema='market' AND table_name='$table' AND ((table_name='seckill_activities' AND column_name='allocation_source') OR (table_name='mall_inventory_allocations' AND column_name='source') OR (table_name='mall_inventory_returns' AND column_name IN ('return_key','destination')) OR (table_name='mall_order_origins' AND column_name IN ('order_no','event_id')) OR (table_name='mall_order_quotes' AND column_name IN ('order_no','price_phase')) OR (table_name='mall_provider_refunds' AND column_name IN ('refund_id','order_no','provider','provider_trade_no','reason','lease_owner')) OR (table_name='mall_mock_provider_refunds' AND column_name IN ('refund_id','provider_trade_no')) OR (table_name='mall_promotion_deadlines' AND column_name IN ('task_type','lease_owner')) OR (table_name='mall_legacy_cutovers' AND column_name IN ('kafka_topic','kafka_group'))) AND (character_set_name<>'ascii' OR collation_name<>'ascii_bin'))=0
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
mall_message_outbox|id:bigint unsigned:NO:<NULL>:auto_increment,event_id:varchar(128):NO:<NULL>:,topic:varchar(127):NO:<NULL>:,event_type:varchar(64):NO:<NULL>:,schema_version:int unsigned:NO:<NULL>:,aggregate_id:varchar(128):NO:<NULL>:,aggregate_version:bigint unsigned:NO:<NULL>:,occurred_at_ms:bigint:NO:<NULL>:,payload_raw:longblob:NO:<NULL>:,payload:json:NO:<NULL>:,deliver_at:bigint:NO:0:,next_run_at:bigint:NO:<NULL>:,status:tinyint:NO:1:,attempt_count:bigint unsigned:NO:0:,lease_owner:varchar(64):NO::,lease_until:bigint:NO:0:,generation:bigint unsigned:NO:0:,last_error:varchar(512):NO::,created_at:bigint:NO:<NULL>:,updated_at:bigint:NO:<NULL>:|PRIMARY:0:1:id,idx_lease_generation:1:1:lease_until,idx_lease_generation:1:2:generation,idx_status_delivery:1:1:status,idx_status_delivery:1:2:deliver_at,idx_status_delivery:1:3:id,idx_status_next:1:1:status,idx_status_next:1:2:next_run_at,idx_status_next:1:3:id,uk_event_id:0:1:event_id
mall_deadline_tasks|id:bigint unsigned:NO:<NULL>:auto_increment,order_no:varchar(21):NO:<NULL>:,task_type:varchar(64):NO:<NULL>:,version:bigint unsigned:NO:<NULL>:,due_at:bigint:NO:<NULL>:,next_run_at:bigint:NO:<NULL>:,status:tinyint:NO:1:,attempt_count:bigint unsigned:NO:0:,lease_owner:varchar(64):NO::,lease_until:bigint:NO:0:,generation:bigint unsigned:NO:0:,last_error:varchar(512):NO::,created_at:bigint:NO:<NULL>:,updated_at:bigint:NO:<NULL>:|PRIMARY:0:1:id,idx_lease_generation:1:1:lease_until,idx_lease_generation:1:2:generation,idx_status_due:1:1:status,idx_status_due:1:2:due_at,idx_status_due:1:3:next_run_at,idx_status_due:1:4:id,uk_order_type_version:0:1:order_no,uk_order_type_version:0:2:task_type,uk_order_type_version:0:3:version
mall_failed_messages|id:bigint unsigned:NO:<NULL>:auto_increment,source:varchar(127):NO:<NULL>:,message_id:varchar(128):NO:<NULL>:,body:longblob:NO:<NULL>:,status:tinyint:NO:1:,generation:bigint unsigned:NO:0:,last_error:varchar(512):NO::,created_at:bigint:NO:<NULL>:,updated_at:bigint:NO:<NULL>:|PRIMARY:0:1:id,idx_status_id:1:1:status,idx_status_id:1:2:id,uk_source_message:0:1:source,uk_source_message:0:2:message_id
mall_task_audits|id:bigint unsigned:NO:<NULL>:auto_increment,source:varchar(127):NO:<NULL>:,message_id:varchar(128):NO:<NULL>:,from_generation:bigint unsigned:NO:<NULL>:,to_generation:bigint unsigned:NO:<NULL>:,operator:varchar(128):NO:<NULL>:,reason:varchar(512):NO:<NULL>:,error:varchar(512):NO::,created_at:bigint:NO:<NULL>:|PRIMARY:0:1:id,idx_source_message:1:1:source,idx_source_message:1:2:message_id,idx_source_message:1:3:id
mall_inventory_allocations|id:bigint unsigned:NO:<NULL>:auto_increment,activity_id:bigint unsigned:NO:<NULL>:,goods_id:bigint unsigned:NO:<NULL>:,source:varchar(32):NO:<NULL>:,total:bigint unsigned:NO:<NULL>:,reserved:bigint unsigned:NO:0:,sold:bigint unsigned:NO:0:,returned:bigint unsigned:NO:0:,version:bigint unsigned:NO:1:,created_at_ms:bigint:NO:<NULL>:,updated_at_ms:bigint:NO:<NULL>:|PRIMARY:0:1:id,idx_goods:1:1:goods_id,idx_goods:1:2:id,uk_activity:0:1:activity_id
mall_inventory_returns|id:bigint unsigned:NO:<NULL>:auto_increment,allocation_id:bigint unsigned:NO:<NULL>:,return_key:varchar(128):NO:<NULL>:,kind:tinyint:NO:<NULL>:,quantity:bigint unsigned:NO:<NULL>:,destination:varchar(32):NO:<NULL>:,version:bigint unsigned:NO:<NULL>:,created_at_ms:bigint:NO:<NULL>:|PRIMARY:0:1:id,idx_allocation:1:1:allocation_id,idx_allocation:1:2:id,uk_allocation_return:0:1:allocation_id,uk_allocation_return:0:2:return_key,uk_allocation_return:0:3:kind
mall_order_origins|id:bigint unsigned:NO:<NULL>:auto_increment,order_no:varchar(21):NO:<NULL>:,event_id:varchar(128):NO:<NULL>:,tenant_id:bigint unsigned:NO:<NULL>:,activity_id:bigint unsigned:NO:<NULL>:,allocation_id:bigint unsigned:NO:<NULL>:,goods_id:bigint unsigned:NO:<NULL>:,promotion_version:bigint unsigned:NO:<NULL>:,policy_version:int unsigned:NO:<NULL>:,accepted_at_ms:bigint:NO:<NULL>:,start_at_ms:bigint:NO:<NULL>:,end_at_ms:bigint:NO:<NULL>:,ordinary_price_cent:bigint:NO:<NULL>:,seckill_price_cent:bigint:NO:<NULL>:,face_value_cent:bigint:NO:<NULL>:,bonus_cent:bigint:NO:<NULL>:,item_type:tinyint:NO:<NULL>:,created_at_ms:bigint:NO:<NULL>:|PRIMARY:0:1:id,idx_activity:1:1:activity_id,idx_activity:1:2:id,uk_event_id:0:1:event_id,uk_order_no:0:1:order_no
mall_order_quotes|id:bigint unsigned:NO:<NULL>:auto_increment,order_no:varchar(21):NO:<NULL>:,quote_version:bigint unsigned:NO:<NULL>:,price_phase:varchar(16):NO:<NULL>:,amount_cent:bigint:NO:<NULL>:,discount_deadline_ms:bigint:NO:<NULL>:,payment_deadline_ms:bigint:NO:<NULL>:,repriced_at_ms:bigint:NO:<NULL>:,created_at_ms:bigint:NO:<NULL>:|PRIMARY:0:1:id,idx_payment_deadline:1:1:payment_deadline_ms,idx_payment_deadline:1:2:id,uk_order_version:0:1:order_no,uk_order_version:0:2:quote_version
mall_provider_refunds|id:bigint unsigned:NO:<NULL>:auto_increment,refund_id:varchar(128):NO:<NULL>:,order_no:varchar(21):NO:<NULL>:,tenant_id:bigint unsigned:NO:<NULL>:,payment_record_id:bigint unsigned:NO:<NULL>:,quote_version:bigint unsigned:NO:<NULL>:,provider:varchar(16):NO:<NULL>:,provider_trade_no:varchar(128):NO:<NULL>:,amount_cent:bigint:NO:<NULL>:,reason:varchar(64):NO:<NULL>:,callback_raw:longblob:NO:<NULL>:,status:tinyint:NO:1:,generation:bigint unsigned:NO:0:,attempt_count:bigint unsigned:NO:0:,lease_owner:varchar(64):NO::,lease_until:bigint:NO:0:,next_run_at:bigint:NO:<NULL>:,last_error:varchar(512):NO::,created_at:bigint:NO:<NULL>:,updated_at:bigint:NO:<NULL>:|PRIMARY:0:1:id,idx_lease_generation:1:1:lease_until,idx_lease_generation:1:2:generation,idx_order:1:1:order_no,idx_order:1:2:id,idx_status_next:1:1:status,idx_status_next:1:2:next_run_at,idx_status_next:1:3:id,uk_provider_trade:0:1:provider,uk_provider_trade:0:2:provider_trade_no,uk_refund_id:0:1:refund_id
mall_mock_provider_refunds|id:bigint unsigned:NO:<NULL>:auto_increment,refund_id:varchar(128):NO:<NULL>:,provider_trade_no:varchar(128):NO:<NULL>:,amount_cent:bigint:NO:<NULL>:,created_at_ms:bigint:NO:<NULL>:|PRIMARY:0:1:id,uk_provider_trade:0:1:provider_trade_no,uk_refund_id:0:1:refund_id
mall_promotion_deadlines|id:bigint unsigned:NO:<NULL>:auto_increment,activity_id:bigint unsigned:NO:<NULL>:,task_type:varchar(64):NO:<NULL>:,promotion_version:bigint unsigned:NO:<NULL>:,due_at:bigint:NO:<NULL>:,status:tinyint:NO:1:,generation:bigint unsigned:NO:0:,attempt_count:bigint unsigned:NO:0:,lease_owner:varchar(64):NO::,lease_until:bigint:NO:0:,next_run_at:bigint:NO:<NULL>:,last_error:varchar(512):NO::,created_at:bigint:NO:<NULL>:,updated_at:bigint:NO:<NULL>:|PRIMARY:0:1:id,idx_lease_generation:1:1:lease_until,idx_lease_generation:1:2:generation,idx_status_due:1:1:status,idx_status_due:1:2:due_at,idx_status_due:1:3:next_run_at,idx_status_due:1:4:id,uk_activity_type_version:0:1:activity_id,uk_activity_type_version:0:2:task_type,uk_activity_type_version:0:3:promotion_version
mall_legacy_cutovers|id:bigint unsigned:NO:<NULL>:auto_increment,activity_id:bigint unsigned:NO:<NULL>:,goods_id:bigint unsigned:NO:<NULL>:,original_price_cent:bigint:NO:<NULL>:,ordinary_price_cent:bigint:NO:0:,start_at_ms:bigint:NO:<NULL>:,end_at_ms:bigint:NO:<NULL>:,effective_deadline_ms:bigint:NO:<NULL>:,phase:tinyint:NO:1:,confirmed:tinyint:NO:0:,migration_after_order_id:bigint unsigned:NO:0:,operator:varchar(128):NO:<NULL>:,reason:varchar(512):NO:<NULL>:,kafka_topic:varchar(127):NO:<NULL>:,kafka_group:varchar(120):NO:<NULL>:,kafka_boundary_raw:longblob:NO:<NULL>:,kafka_boundary_json:json:NO:<NULL>:,created_at_ms:bigint:NO:<NULL>:,updated_at_ms:bigint:NO:<NULL>:|PRIMARY:0:1:id,idx_phase_id:1:1:phase,idx_phase_id:1:2:id,uk_activity:0:1:activity_id
LAYOUT
  valid="$(sql "SELECT COUNT(*)=1 FROM information_schema.check_constraints c JOIN information_schema.table_constraints t USING (constraint_schema,constraint_name) WHERE t.table_schema='market' AND t.table_name='cart_items' AND t.constraint_name='chk_qty' AND t.enforced='YES' AND REPLACE(c.check_clause,' ','')='(\`qty\`between1and99)'")" || fail '校验 chk_qty 的 SQL 失败'
  [ "$valid" = 1 ] || fail '不兼容的 cart_items.chk_qty'
  if [ "$promotion_layout" = new ]; then
    while IFS='|' read -r table constraint expression; do
      valid="$(sql "SELECT COUNT(*)=1 FROM information_schema.check_constraints c JOIN information_schema.table_constraints t USING (constraint_schema,constraint_name) WHERE t.table_schema='market' AND t.table_name='$table' AND t.constraint_name='$constraint' AND t.enforced='YES' AND REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(c.check_clause,' ',''),CHAR(96),''),CHAR(92),''),CHAR(39),''),'_utf8mb4','')='$expression'")" || fail '校验促销约束失败'
      [ "$valid" = 1 ] || fail "不兼容的 $table.$constraint；未执行迁移"
    done <<'PROMOTION_CHECKS'
mall_inventory_allocations|chk_allocation_counts|((totalbetween1and1000000)and(reserved<=total)and(sold<=(total-reserved))and(returned<=((total-reserved)-sold)))
mall_inventory_allocations|chk_allocation_source|(sourcein(finite_goods,unlimited,legacy_independent))
mall_inventory_returns|chk_return_quantity|(quantitybetween1and1000000)
mall_inventory_returns|chk_return_kind|(kindin(1,2))
mall_inventory_returns|chk_return_destination|(destinationin(ordinary_goods,activity_pool,unlimited,legacy_pool))
PROMOTION_CHECKS
  fi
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

# Detect only old/all-new; exact types/indexes/collation are verified below.
# A partially added fence is not a safe layout and is never repaired implicitly.
promotion_layout=old
promotion_columns="$(sql "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema='market' AND ((table_name='goods' AND column_name IN ('sale_mode','sale_mode_version','active_promotion_id')) OR (table_name='seckill_activities' AND column_name IN ('policy_version','promotion_version','ordinary_price_cent','effective_deadline_ms','stop_at_ms','promotion_state','allocation_id','allocation_source')))")" || fail '读取促销布局失败'
promotion_tables="$(sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market' AND table_name IN ('mall_inventory_allocations','mall_inventory_returns')")" || fail '读取促销表失败'
case "$promotion_columns:$promotion_tables" in 0:0) ;; 11:2) promotion_layout=new;; *) fail '部分促销布局；未执行任何 DDL';; esac
execution_layout=old
fence_columns="$(sql "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema='market' AND table_name='fulfillment_tasks' AND column_name IN ('generation','lease_owner','lease_until','effect_state','dependency_attempts','execution_payload')")" || fail '读取执行布局失败'
case "$fence_columns" in 0) ;; 6) execution_layout=new;; *) fail '部分履约执行布局；未执行任何 DDL';; esac
# Quote layout: exactly zero or both new columns and both new tables. A partial
# additive crash is refused, never repaired implicitly.
quote_layout=old
quote_columns="$(sql "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema='market' AND ((table_name='mall_orders' AND column_name='current_quote_version') OR (table_name='payment_records' AND column_name='quote_version'))")" || fail '读取报价布局失败'
quote_tables="$(sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market' AND table_name IN ('mall_order_origins','mall_order_quotes')")" || fail '读取报价表失败'
case "$quote_columns:$quote_tables" in 0:0) ;; 2:2) quote_layout=new;; *) fail '部分报价布局；未执行任何 DDL';; esac
# Lease layout: exactly zero or all four managed create-lease columns plus the
# two-column lease index. index-only or columns-only crashes are refused before
# any DDL; exact type/default/collation/uniqueness is verified by verify_layout.
lease_layout=old
lease_columns="$(sql "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema='market' AND table_name='seckill_outbox' AND column_name IN ('generation','lease_owner','lease_until','dependency_attempts')")" || fail '读取秒杀建单租约布局失败'
lease_index="$(sql "SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema='market' AND table_name='seckill_outbox' AND index_name='idx_lease_generation'")" || fail '读取秒杀建单租约索引失败'
case "$lease_columns:$lease_index" in 0:0) ;; 4:2) lease_layout=new;; *) fail '部分秒杀建单租约布局；未执行任何 DDL';; esac
# Provider-refund layout: exactly zero or both new tables. A partial additive
# crash is refused, never repaired implicitly.
refund_layout=old
refund_tables="$(sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market' AND table_name IN ('mall_provider_refunds','mall_mock_provider_refunds')")" || fail '读取渠道退款布局失败'
case "$refund_tables" in 0) ;; 2) refund_layout=new;; *) fail '部分渠道退款布局；未执行任何 DDL';; esac
# Promotion-deadline layout: exactly zero or the one complete table. The table's
# exact types/defaults/index uniqueness are verified by verify_layout; a hand-made
# partial or mismatched table is refused before any DDL.
deadline_layout=old
deadline_tables="$(sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market' AND table_name='mall_promotion_deadlines'")" || fail '读取促销截止布局失败'
case "$deadline_tables" in 0) ;; 1) deadline_layout=new;; *) fail '部分促销截止布局；未执行任何 DDL';; esac
# Legacy-cutover layout: exactly zero or the one complete table. Exact
# types/defaults/index uniqueness/collation are verified by verify_layout; a
# hand-made partial or mismatched table is refused before any DDL.
cutover_layout=old
cutover_tables="$(sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market' AND table_name='mall_legacy_cutovers'")" || fail '读取 legacy 切换布局失败'
case "$cutover_tables" in 0) ;; 1) cutover_layout=new;; *) fail '部分 legacy 切换布局；未执行任何 DDL';; esac

# Nine means precisely the baseline, not any arbitrary nine tables.
tables_now="$(sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market'")" || fail '读取表数失败'
case "$tables_now" in
  0)
    verify_database_defaults
    info '空库：逐字应用 docs/spec/db-schema.sql'
    mcysql < "$SCHEMA_FILE" || fail 'db-schema.sql 执行失败'
    execution_layout=new
    promotion_layout=new
    quote_layout=new
    lease_layout=new
    refund_layout=new
    deadline_layout=new
    cutover_layout=new
    ;;
  9)
    [ "$promotion_layout" = old ] && [ "$quote_layout" = old ] || fail "不兼容的旧促销/报价布局"
    verify_database_defaults
    verify_layout 9
    info '九表基线：先应用 alter-004，再应用 alter-005'
    mcysql market < "$ALTER_FILE" || fail 'alter-004 执行失败'
    verify_layout 10
    mcysql market < "$TASK_ALTER_FILE" || fail 'alter-005 执行失败'
    ;;
  10)
    [ "$promotion_layout" = old ] && [ "$quote_layout" = old ] || fail "不兼容的旧促销/报价布局"
    verify_database_defaults
    verify_layout 10
    info '十表基线：只应用 additive alter-005-mall-message-tasks.sql'
    mcysql market < "$TASK_ALTER_FILE" || fail 'alter-005 执行失败'
    ;;
  14)
    [ "$promotion_layout" = old ] && [ "$quote_layout" = old ] || fail "部分促销/报价布局；未执行任何 DDL"
    verify_database_defaults
    verify_layout 14
    info 'market 库已有 14 张经校验的表（待增量促销迁移）'
    ;;
  16)
    [ "$promotion_layout" = new ] && [ "$execution_layout" = new ] || fail '部分促销/执行布局；未执行任何 DDL'
    verify_database_defaults
    verify_layout 16
    info '十六表基线：待增量报价迁移'
    ;;
  18)
    [ "$promotion_layout" = new ] && [ "$execution_layout" = new ] && [ "$quote_layout" = new ] || fail '部分促销/执行/报价布局；未执行任何 DDL'
    verify_database_defaults
    verify_layout 18
    ;;
  20)
    [ "$promotion_layout" = new ] && [ "$execution_layout" = new ] && [ "$quote_layout" = new ] || fail '部分促销/执行/报价布局；未执行任何 DDL'
    [ "$refund_layout" = new ] || fail '部分渠道退款布局；未执行任何 DDL'
    [ "$deadline_layout" = old ] || fail '部分促销截止布局；未执行任何 DDL'
    [ "$cutover_layout" = old ] || fail '部分 legacy 切换布局；未执行任何 DDL'
    verify_database_defaults
    verify_layout 20
    ;;
  21)
    [ "$promotion_layout" = new ] && [ "$execution_layout" = new ] && [ "$quote_layout" = new ] || fail '部分促销/执行/报价布局；未执行任何 DDL'
    [ "$refund_layout" = new ] || fail '部分渠道退款布局；未执行任何 DDL'
    [ "$deadline_layout" = new ] || fail '部分促销截止布局；未执行任何 DDL'
    [ "$cutover_layout" = old ] || fail '部分 legacy 切换布局；未执行任何 DDL'
    verify_database_defaults
    verify_layout 21
    ;;
  22)
    [ "$promotion_layout" = new ] && [ "$execution_layout" = new ] && [ "$quote_layout" = new ] || fail '部分促销/执行/报价布局；未执行任何 DDL'
    [ "$refund_layout" = new ] || fail '部分渠道退款布局；未执行任何 DDL'
    [ "$deadline_layout" = new ] || fail '部分促销截止布局；未执行任何 DDL'
    [ "$cutover_layout" = new ] || fail '部分 legacy 切换布局；未执行任何 DDL'
    verify_database_defaults
    verify_layout 22
    ;;
  *) fail "部分或未知布局：market 表数=${tables_now}；未执行任何 DDL";;
esac

if [ "$execution_layout" = old ]; then
  verify_layout 14
  info '旧履约布局：应用 additive alter-006-order-task-execution.sql'
  mcysql market < "$EXECUTION_ALTER_FILE" || fail 'alter-006 执行失败'
  execution_layout=new
fi

if [ "$promotion_layout" = old ]; then
  verify_layout 14
  info '旧十四表布局：应用 additive alter-007-goods-promotion.sql'
  mcysql market < "$PROMOTION_ALTER_FILE" || fail 'alter-007 执行失败'
  promotion_layout=new
fi

if [ "$quote_layout" = old ]; then
  verify_layout 16
  info '旧十六表布局：应用 additive alter-008-order-quotes.sql'
  mcysql market < "$QUOTE_ALTER_FILE" || fail 'alter-008 执行失败'
  quote_layout=new
fi

if [ "$lease_layout" = old ]; then
  verify_layout 18
  info '旧秒杀建单租约布局：应用 additive alter-009-seckill-create-lease.sql'
  mcysql market < "$LEASE_ALTER_FILE" || fail 'alter-009 执行失败'
  lease_layout=new
fi

if [ "$refund_layout" = old ]; then
  verify_layout 18
  info '旧十八表布局：应用 additive alter-010-provider-refunds.sql'
  mcysql market < "$REFUND_ALTER_FILE" || fail 'alter-010 执行失败'
  refund_layout=new
fi

if [ "$deadline_layout" = old ]; then
  verify_layout 20
  info '旧二十表布局：应用 additive alter-011-promotion-deadlines.sql'
  mcysql market < "$PROMOTION_DEADLINE_ALTER_FILE" || fail 'alter-011 执行失败'
  deadline_layout=new
fi

if [ "$cutover_layout" = old ]; then
  verify_layout 21
  info '旧二十一表布局：应用 additive alter-012-legacy-cutovers.sql'
  mcysql market < "$CUTOVER_ALTER_FILE" || fail 'alter-012 执行失败'
  cutover_layout=new
fi

tables="$(sql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market'")" || fail '复核表数失败'
[ "$tables" = "$EXPECTED_TABLES" ] || fail "market 表数=${tables}（期望 ${EXPECTED_TABLES}）"
verify_layout 22
pass "market 表数=${tables}；布局符合权威 DDL"
cats="$(sql 'SELECT COUNT(*) FROM market.categories')" || fail '复核品类失败'
[ "$cats" = 6 ] || fail "categories=${cats}（期望 6）"
pass 'categories=6'
names="$(sql 'SELECT GROUP_CONCAT(name ORDER BY sort) FROM market.categories')" || fail '读取品类名称失败'
info "品类：$names"
printf 'SCHEMA APPLY: PASS\n'
