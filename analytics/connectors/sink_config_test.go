// Sink 配置与它订阅的 topic 的契约测试（Plan 4 Task 3 的补充）。
//
// 为什么需要它：`sink_integration_test.py` 只证明"一条形状正确的记录能落表"，
// 它自己造 topic、造记录，所以它永远看不到真实生产者的形状。实测发现，
// `analytics-facts-sink` 订阅了 `seckill.orders`，而该 topic 的唯一真实生产者
// （Go mall-seckill）写的是冻结的 `ReservationEventV2`——没有 `occurred_at`、
// 没有 `event_id`。把一条这样的记录投进去，连接器任务永久 FAILED：
//
//	Code: 41 ... Cannot read DateTime: neither Date nor Time was parsed
//	successfully: while executing 'FUNCTION parseDateTimeBestEffort(occurred_at)'
//
// 一个坏记录让整条事实流停摆。配置层面的修复是：只有共享信封形状的 topic 才
// 能进 `raw_fact`；冻结的 legacy topic 进它自己的表（`raw_seckill`），该表的列
// 就是冻结 payload 的列，不需要 `occurred_at`。
//
// 这些测试读的是仓库里提交的连接器配置和 Kafka 绑定，不读运行中的集群；它们
// 会让失败的改动是"把 seckill.orders 重新指向 raw_fact"或"从 raw_seckill 的
// 列里删掉冻结 payload 的字段"。
package connectors_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type connectorFile struct {
	Name   string            `json:"name"`
	Config map[string]string `json:"config"`
}

func loadConnector(t *testing.T, name string) connectorFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(".", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var file connectorFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return file
}

func topicTableMap(t *testing.T, config map[string]string) map[string]string {
	t.Helper()
	mapping := map[string]string{}
	for _, pair := range strings.Split(config["topic2TableMap"], ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		parts := strings.SplitN(pair, "=", 2)
		if len(parts) != 2 {
			t.Fatalf("topic2TableMap entry %q is not topic=table", pair)
		}
		mapping[parts[0]] = parts[1]
	}
	return mapping
}

// TestTheFactsSinkNeverRoutesALegacyShapeIntoRawFact fails if any topic the
// facts sink subscribes to maps to raw_fact without carrying the shared
// envelope. `seckill.orders` is the concrete case: its producer writes the
// frozen reservation shape, whose absence of occurred_at is what killed the
// task live.
func TestTheFactsSinkNeverRoutesALegacyShapeIntoRawFact(t *testing.T) {
	file := loadConnector(t, "clickhouse-sink.json")
	topics := strings.Split(file.Config["topics"], ",")
	mapping := topicTableMap(t, file.Config)
	for _, topic := range topics {
		topic = strings.TrimSpace(topic)
		table, ok := mapping[topic]
		if !ok {
			t.Fatalf("topic %q has no topic2TableMap entry", topic)
		}
		if table == "raw_fact" && !strings.HasPrefix(topic, "commerce.") {
			t.Fatalf("topic %q is routed to raw_fact; only shared-envelope commerce topics carry occurred_at", topic)
		}
	}
}

// TestTheLegacySeckillTopicHasItsOwnTable fails if the frozen seckill topic is
// dropped from the sink entirely. Analytics must still read it; the fix is a
// dedicated table, not silence.
func TestTheLegacySeckillTopicHasItsOwnTable(t *testing.T) {
	file := loadConnector(t, "clickhouse-sink.json")
	if !strings.Contains(file.Config["topics"], "seckill.orders") {
		t.Fatal("seckill.orders is no longer subscribed; analytics would stop seeing reservations")
	}
	mapping := topicTableMap(t, file.Config)
	if got := mapping["seckill.orders"]; got != "raw_seckill" {
		t.Fatalf("seckill.orders maps to %q, want raw_seckill", got)
	}
}

// TestTheRawSeckillTableCarriesTheFrozenPayload fails if the legacy table stops
// having a column for a field the producer actually sends. A missing column
// here is the same permanent task failure one step later: the sink cannot drop
// an unknown field.
func TestTheRawSeckillTableCarriesTheFrozenPayload(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "clickhouse", "migrations", "0003_raw_seckill.sql"))
	if err != nil {
		t.Fatalf("read raw_seckill migration: %v", err)
	}
	// Only the DDL counts: the file's comments quote the failing expression on
	// purpose, to explain why the table exists. Grepping the prose would make a
	// correct file fail.
	var ddl strings.Builder
	for _, line := range strings.Split(string(raw), "\n") {
		if index := strings.Index(line, "--"); index >= 0 {
			line = line[:index]
		}
		ddl.WriteString(line)
		ddl.WriteString("\n")
	}
	schema := ddl.String()
	for _, column := range []string{
		"voucher", "activity_id", "tenant_id", "goods_id", "price_cent",
		"face_cent", "bonus_cent", "item_type", "created_ms",
		"event_id", "transport_version", "policy_version",
		"ordinary_price_cent", "discount_deadline_ms", "allocation_id",
		"promotion_version", "start_at_ms", "end_at_ms",
	} {
		if !strings.Contains(schema, column) {
			t.Fatalf("raw_seckill has no %q column; the frozen payload carries it", column)
		}
	}
	// The table must not depend on occurred_at: the frozen payload has none.
	if strings.Contains(schema, "parseDateTimeBestEffort(occurred_at)") {
		t.Fatal("raw_seckill derives its date from occurred_at, which the frozen payload never sends")
	}
}

// TestABadRecordIsQuarantinedInsteadOfStoppingTheSink fails if a sink keeps
// `errors.tolerance: none` with no dead-letter queue.
//
// <p>That combination is exactly what froze the offset live: one record whose
// shape the sink cannot write makes the task FAIL permanently, and every record
// behind it — from every topic on that connector — stops being ingested. Plan
// Task 3 Step 1 names "bad schema / DLQ" as a case to cover. The fix is a
// dead-letter queue: a record the sink rejects goes there with its identity and
// reason, the task keeps running, and the bad record is recoverable rather than
// lost.
func TestABadRecordIsQuarantinedInsteadOfStoppingTheSink(t *testing.T) {
	for _, name := range []string{"clickhouse-sink.json", "clickhouse-behavior-sink.json"} {
		file := loadConnector(t, name)
		tolerance := file.Config["errors.tolerance"]
		if tolerance != "none" {
			t.Fatalf("%s: errors.tolerance is %q; this test pins the quarantine design, not a skip-everything policy", name, tolerance)
		}
		if file.Config["errors.deadletterqueue.topic.name"] == "" {
			t.Fatalf("%s: errors.tolerance=none with no dead-letter queue means one bad record stops the whole sink", name)
		}
		if file.Config["errors.deadletterqueue.context.headers.enable"] != "true" {
			t.Fatalf("%s: the DLQ record must carry the reason headers, or an operator cannot tell why it was rejected", name)
		}
	}
}

// TestTheQuarantineTopicIsProvisioned fails if the DLQ topic is named in the
// connector but not created. A connector configured to write to a topic that
// does not exist turns the quarantine into the same permanent failure it was
// meant to prevent.
func TestTheQuarantineTopicIsProvisioned(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "compose", "docker-compose.yml"))
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	compose := string(raw)
	for _, name := range []string{"clickhouse-sink.json", "clickhouse-behavior-sink.json"} {
		file := loadConnector(t, name)
		topic := file.Config["errors.deadletterqueue.topic.name"]
		if topic == "" {
			continue
		}
		if !strings.Contains(compose, topic) {
			t.Fatalf("%s quarantines to %q, but the compose kafka-init does not create it", name, topic)
		}
	}
}

// TestTheSinksProjectNestedContextIntoTopLevelColumns fails if either sink
// stops enabling JSON object strings or the ClickHouse schema stops deriving
// subject_id and related columns from context. The shared envelope carries
// those fields nested under context; without both halves the sink writes NULL
// into every subject/workspace/session column and cross-event joins go empty.
func TestTheSinksProjectNestedContextIntoTopLevelColumns(t *testing.T) {
	for _, name := range []string{"clickhouse-sink.json", "clickhouse-behavior-sink.json"} {
		file := loadConnector(t, name)
		if !strings.Contains(file.Config["clickhouseSettings"], "input_format_json_read_objects_as_strings=1") {
			t.Fatalf("%s does not set input_format_json_read_objects_as_strings=1; nested context would be rejected or dropped", name)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "clickhouse", "migrations", "0004_context_columns.sql"))
	if err != nil {
		t.Fatalf("read context columns migration: %v", err)
	}
	migration := string(raw)
	for _, table := range []string{"raw_behavior", "raw_fact"} {
		if !strings.Contains(migration, "ALTER TABLE analytics."+table) ||
			!strings.Contains(migration, "ADD COLUMN IF NOT EXISTS context String") {
			t.Fatalf("%s lacks the context column migration", table)
		}
	}
	for _, column := range []string{"subject_id", "workspace_id", "session_id", "traceparent", "request_id"} {
		if !strings.Contains(migration, "MODIFY COLUMN "+column) ||
			!strings.Contains(migration, "JSONExtractString(context, '"+column+"')") {
			t.Fatalf("context migration does not derive %s from context", column)
		}
	}
}
