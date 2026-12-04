package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

func repository(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate repository")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "../../../.."))
}

// Execute only the seed's final information_schema predicate, never seed SQL
// writes or ai_gateway references. The schema is owned by storetest.New.
func TestSchemaSeedGoodsFourteenTablePredicate(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	data, err := os.ReadFile(filepath.Join(repository(t), "scripts/seed-goods.sql"))
	if err != nil {
		t.Fatal(err)
	}
	var predicate string
	for _, statement := range strings.Split(string(data), ";") {
		if strings.Contains(statement, "AS tables_count") && strings.Contains(statement, "information_schema.tables") {
			start := strings.Index(statement, "SELECT\n")
			if start < 0 {
				t.Fatal("missing table predicate SELECT")
			}
			predicate = statement[start:]
			break
		}
	}
	if predicate == "" {
		t.Fatal("missing actual seed table predicate")
	}
	var name string
	if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(name, "market_test_") {
		t.Fatal("seed predicate requires owned schema")
	}
	predicate = strings.ReplaceAll(predicate, "'market'", "'"+name+"'")
	var status string
	var count int
	if err := s.DB().Raw(predicate).Row().Scan(&status, &count); err != nil {
		t.Fatal(err)
	}
	if status != "PASS" || count != 22 {
		t.Errorf("fresh seed predicate=%s count=%d want PASS/22", status, count)
	}
	dropTask9b2aCutovers(t, s)
	dropTask9b1Deadlines(t, s)
	dropTask7aRefunds(t, s)
	dropTask6aQuotes(t, s)
	dropTask5aPromotion(t, s)
	for _, table := range []string{"mall_message_outbox", "mall_deadline_tasks", "mall_failed_messages", "mall_task_audits"} {
		if err := s.DB().Exec("DROP TABLE `" + table + "`").Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB().Raw(predicate).Row().Scan(&status, &count); err != nil {
		t.Fatal(err)
	}
	if status != "FAIL" || count != 10 {
		t.Errorf("old seed predicate=%s count=%d want FAIL/10", status, count)
	}
}

func TestSchemaBootstrapAndAdditiveMigration(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	var tables, categories int64
	if err := s.DB().Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE()").Scan(&tables).Error; err != nil {
		t.Fatal(err)
	}
	if tables != 22 {
		t.Fatalf("bootstrap tables=%d want=22", tables)
	}
	if err := s.DB().Table("categories").Count(&categories).Error; err != nil {
		t.Fatal(err)
	}
	if categories != 6 {
		t.Fatalf("categories=%d", categories)
	}
	id := storetest.SeedActivity(t, s, 10, 0)
	// Only this test's disposable schema is modified; neither market nor ai_gateway is used.
	if err := s.DB().Exec("DROP TABLE seckill_outbox").Error; err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile(filepath.Join(repository(t), "scripts/alter-004-seckill-outbox.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ddl), "USE ") || strings.Contains(string(ddl), "CREATE DATABASE") {
		t.Fatal("additive migration must use caller-selected database")
	}
	for i := 0; i < 2; i++ {
		if err := s.DB().Exec(string(ddl)).Error; err != nil {
			t.Fatalf("migration run %d: %v", i+1, err)
		}
	}
	row, err := s.GetActivity(context.Background(), id)
	if err != nil || row == nil {
		t.Fatalf("migration lost existing activity: %+v %v", row, err)
	}
	enqueue(t, s, "S20261127000000000001", 1, []byte(`{}`), row.StartAt)
}

// Execute the script's actual read-only layout predicates against a disposable
// schema, so the fake docker route tests cannot hide invalid verification SQL.
func TestSchemaLayoutVerificationUsesAuthoritativeDDL(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	data, err := os.ReadFile(filepath.Join(repository(t), "scripts/schema-apply.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	start := strings.Index(script, "LAYOUT'\n")
	end := strings.Index(script, "\nLAYOUT\n")
	if start < 0 || end < 0 {
		t.Fatal("missing layout signatures")
	}
	var name string
	if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("SET SESSION group_concat_max_len=16384").Error; err != nil {
		t.Fatal(err)
	}
	queryStart := strings.Index(script, "SELECT (\n")
	queryEnd := strings.Index(script, "\n    )\")")
	if queryStart < 0 || queryEnd < 0 {
		t.Fatal("missing layout predicate")
	}
	query := script[queryStart:queryEnd] + "\n)"
	for _, line := range strings.Split(script[start+len("LAYOUT'\n"):end], "\n") {
		parts := strings.Split(line, "|")
		if len(parts) != 3 {
			t.Fatalf("bad signature: %q", line)
		}
		if parts[0] == "goods" {
			parts[1] += ",sale_mode:tinyint:NO:0:,sale_mode_version:bigint unsigned:NO:0:,active_promotion_id:bigint unsigned:NO:0:"
		}
		if parts[0] == "seckill_activities" {
			parts[1] += ",policy_version:int unsigned:NO:0:,promotion_version:bigint unsigned:NO:0:,ordinary_price_cent:bigint:NO:0:,effective_deadline_ms:bigint:NO:0:,stop_at_ms:bigint:NO:0:,promotion_state:tinyint:NO:0:,allocation_id:bigint unsigned:NO:0:,allocation_source:varchar(32):NO:legacy_independent:"
		}
		if parts[0] == "mall_orders" {
			parts[1] += ",current_quote_version:bigint unsigned:NO:0:"
		}
		if parts[0] == "payment_records" {
			parts[1] += ",quote_version:bigint unsigned:NO:0:"
		}
		if parts[0] == "fulfillment_tasks" {
			parts[1] += ",generation:bigint unsigned:NO:0:,lease_owner:varchar(64):NO::,lease_until:bigint:NO:0:,effect_state:tinyint:NO:0:,dependency_attempts:bigint unsigned:NO:0:,execution_payload:longblob:NO:<EMPTY_BLOB>:default_generated"
			parts[2] = strings.Replace(parts[2], "PRIMARY:0:1:id,", "PRIMARY:0:1:id,idx_lease_generation:1:1:lease_until,idx_lease_generation:1:2:generation,", 1)
		}
		if parts[0] == "seckill_outbox" {
			parts[1] += ",generation:bigint unsigned:NO:0:,lease_owner:varchar(64):NO::,lease_until:bigint:NO:0:,dependency_attempts:bigint unsigned:NO:0:"
			parts[2] = strings.Replace(parts[2], "PRIMARY:0:1:id,", "PRIMARY:0:1:id,idx_lease_generation:1:1:lease_until,idx_lease_generation:1:2:generation,", 1)
		}
		// The authoritative fresh layout already includes the cutover and refund
		// tables; no
		// additive suffix is needed, so their descriptors are checked verbatim.
		q := strings.NewReplacer("$table", parts[0], "$columns", parts[1], "$indexes", parts[2], "'market'", "'"+name+"'").Replace(query)
		var valid int
		if err := s.DB().Raw(q).Scan(&valid).Error; err != nil {
			t.Fatalf("%s SQL: %v", parts[0], err)
		}
		if valid != 1 {
			t.Errorf("authoritative %s rejected by layout predicate", parts[0])
		}
	}
	checkStart := strings.Index(script, "SELECT COUNT(*)=1 FROM information_schema.check_constraints")
	checkEnd := strings.Index(script[checkStart:], "\")")
	check := script[checkStart : checkStart+checkEnd]
	check = strings.ReplaceAll(check, "'market'", "'"+name+"'")
	check = strings.ReplaceAll(check, "\\`", "`")
	var valid int
	if err := s.DB().Raw(check).Scan(&valid).Error; err != nil {
		t.Fatal(err)
	}
	if valid != 1 {
		t.Error("authoritative cart check rejected")
	}
	// An incompatible column must be rejected by the exact same predicate. The
	// descriptor is extended with the current additive layout so the modified
	// retry_count is the sole incompatibility, not a missing lease fence.
	if err := s.DB().Exec("ALTER TABLE seckill_outbox MODIFY retry_count BIGINT NOT NULL DEFAULT 0").Error; err != nil {
		t.Fatal(err)
	}
	line := strings.Split(script[start+len("LAYOUT'\n"):end], "\n")
	var seckillOutbox string
	for _, candidate := range line {
		if strings.HasPrefix(candidate, "seckill_outbox|") {
			seckillOutbox = candidate
			break
		}
	}
	if seckillOutbox == "" {
		t.Fatal("missing seckill_outbox signature")
	}
	parts := strings.Split(seckillOutbox, "|")
	parts[1] += ",generation:bigint unsigned:NO:0:,lease_owner:varchar(64):NO::,lease_until:bigint:NO:0:,dependency_attempts:bigint unsigned:NO:0:"
	parts[2] = strings.Replace(parts[2], "PRIMARY:0:1:id,", "PRIMARY:0:1:id,idx_lease_generation:1:1:lease_until,idx_lease_generation:1:2:generation,", 1)
	q := strings.NewReplacer("$table", parts[0], "$columns", parts[1], "$indexes", parts[2], "'market'", "'"+name+"'").Replace(query)
	if err := s.DB().Raw(q).Scan(&valid).Error; err != nil {
		t.Fatal(err)
	}
	if valid != 0 {
		t.Fatal("incompatible column accepted")
	}
}

func TestStoretestIsolationAndClean(t *testing.T) {
	t.Parallel()
	a, ra, ca := storetest.New(t)
	defer ca()
	b, rb, cb := storetest.New(t)
	defer cb()
	var na, nb string
	if err := a.DB().Raw("SELECT DATABASE()").Scan(&na).Error; err != nil {
		t.Fatal(err)
	}
	if err := b.DB().Raw("SELECT DATABASE()").Scan(&nb).Error; err != nil {
		t.Fatal(err)
	}
	if na == nb || !strings.HasPrefix(na, "market_test_") || ra.Options().Addr == rb.Options().Addr {
		t.Fatal("fixtures share global resources")
	}
	storetest.SeedActivity(t, a, 10, 0)
	id := storetest.SeedActivity(t, b, 20, 0)
	ctx := context.Background()
	if err := ra.Set(ctx, "seckill:voucher:seq", 1, 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rb.Set(ctx, "seckill:voucher:seq", 2, 0).Err(); err != nil {
		t.Fatal(err)
	}
	storetest.Clean(t, a, ra)
	rows, err := a.ListActivities(ctx)
	if err != nil || len(rows) != 0 {
		t.Fatalf("clean: %+v %v", rows, err)
	}
	row, err := b.GetActivity(ctx, id)
	if err != nil || row == nil {
		t.Fatalf("other schema modified: %+v %v", row, err)
	}
	if n, err := rb.Get(ctx, "seckill:voucher:seq").Int(); err != nil || n != 2 {
		t.Fatalf("other Redis modified: %d %v", n, err)
	}
}

// TestSchemaDockerSQLHelper is a fake docker transport, not a real docker call.
// Its subprocess executes script SQL only inside the parent test's owned schema.
func TestSchemaDockerSQLHelper(t *testing.T) {
	name := os.Getenv("TASK2_SCHEMA_SQL_NAME")
	if name == "" {
		return
	}
	if !strings.HasPrefix(name, "market_test_") || strings.Trim(name[len("market_test_"):], "0123456789abcdef") != "" || len(name) != 44 {
		t.Fatal("unowned schema")
	}
	endpoint := os.Getenv("SECKILL_TEST_MYSQL_DSN")
	if endpoint == "" {
		endpoint = "root:root@tcp(127.0.0.1:3307)/?charset=utf8mb4"
	}
	cfg, err := mysql.ParseDSN(endpoint)
	if err != nil {
		t.Fatal("invalid test SQL endpoint")
	}
	cfg.DBName = name
	cfg.MultiStatements = true
	cfg.Timeout = 2 * time.Second
	cfg.ReadTimeout = 5 * time.Second
	cfg.WriteTimeout = 5 * time.Second
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	query := ""
	for i, arg := range os.Args {
		if arg == "-e" && i+1 < len(os.Args) && !strings.HasPrefix(os.Args[i+1], "MYSQL_PWD=") {
			query = os.Args[i+1]
		}
	}
	rewrite := strings.NewReplacer("'market'", "'"+name+"'", "`market`", "`"+name+"`", "market.categories", "`"+name+"`.categories")
	if query != "" {
		rows, err := db.Query(rewrite.Replace(query))
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var value string
			if err := rows.Scan(&value); err != nil {
				t.Fatal(err)
			}
			fmt.Println(value)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	} else {
		ddl, err := io.ReadAll(os.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(os.Getenv("TASK2_SCHEMA_SQL_WRITES"), []byte("DDL attempted\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(rewrite.Replace(string(ddl))); err != nil {
			t.Fatal(err)
		}
	}
	// Do not add the test harness's PASS marker to mysql's bare query output.
	os.Exit(0)
}

func task2SQLScript(t *testing.T, name string) (string, string, error) {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"scripts", "docs/spec", "deploy/compose", "bin"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"scripts/schema-apply.sh", "scripts/alter-004-seckill-outbox.sql", "scripts/alter-005-mall-message-tasks.sql", "scripts/alter-006-order-task-execution.sql", "scripts/alter-007-goods-promotion.sql", "scripts/alter-008-order-quotes.sql", "scripts/alter-009-seckill-create-lease.sql", "scripts/alter-010-provider-refunds.sql", "scripts/alter-011-promotion-deadlines.sql", "scripts/alter-012-legacy-cutovers.sql", "docs/spec/db-schema.sql"} {
		data, err := os.ReadFile(filepath.Join(repository(t), file))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, file), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "deploy/compose/.env"), []byte("MYSQL_ROOT_PASSWORD=fake-test-only\n"), 0600); err != nil {
		t.Fatal(err)
	}
	shim := "#!/usr/bin/env bash\nexec \"$TASK2_SCHEMA_TEST_BINARY\" -test.run='^TestSchemaDockerSQLHelper$' -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(root, "bin/docker"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	writes := filepath.Join(root, "writes")
	cmd := exec.Command("bash", filepath.Join(root, "scripts/schema-apply.sh"))
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), "TASK2_SCHEMA_TEST_BINARY="+binary, "TASK2_SCHEMA_SQL_NAME="+name, "TASK2_SCHEMA_SQL_WRITES="+writes)
	output, runErr := cmd.CombinedOutput()
	return string(output), writes, runErr
}

func TestSchemaTask4PartialExecutionRejectsBeforeWrites(t *testing.T) {
	for _, drop := range []string{"DROP COLUMN dependency_attempts", "MODIFY lease_owner VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL DEFAULT ''"} {
		t.Run(drop, func(t *testing.T) {
			s, _, cleanup := storetest.New(t)
			defer cleanup()
			var name string
			if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Exec("ALTER TABLE fulfillment_tasks " + drop).Error; err != nil {
				t.Fatal(err)
			}
			output, writes, err := task2SQLScript(t, name)
			if err == nil {
				t.Fatalf("malformed fence accepted: %s", output)
			}
			if _, err := os.Stat(writes); !os.IsNotExist(err) {
				t.Fatalf("malformed fence attempted writes: %v %s", err, output)
			}
		})
	}
}

// Task6a: a partial additive quote layout must fail closed before any DDL.
func TestSchemaTask6aPartialQuoteLayoutRejectsBeforeWrites(t *testing.T) {
	for _, drop := range []string{
		"DROP TABLE mall_order_quotes",
		"ALTER TABLE mall_order_origins DROP INDEX uk_event_id",
		"ALTER TABLE mall_order_origins MODIFY order_no VARCHAR(21) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL",
		"ALTER TABLE mall_orders DROP COLUMN current_quote_version",
	} {
		t.Run(drop, func(t *testing.T) {
			s, _, cleanup := storetest.New(t)
			defer cleanup()
			var name string
			if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Exec(drop).Error; err != nil {
				t.Fatal(err)
			}
			output, writes, err := task2SQLScript(t, name)
			if err == nil {
				t.Fatalf("partial quote layout accepted: %s", output)
			}
			if _, err := os.Stat(writes); !os.IsNotExist(err) {
				t.Fatalf("partial quote layout attempted writes: %v %s", err, output)
			}
		})
	}
}

func TestSchemaTask4OldExecutionRoutes(t *testing.T) {
	for _, count := range []int{9, 10, 14} {
		t.Run(fmt.Sprintf("old_%d", count), func(t *testing.T) {
			s, _, cleanup := storetest.New(t)
			defer cleanup()
			var name string
			if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
				t.Fatal(err)
			}
			dropTask9b2aCutovers(t, s)
			dropTask9b1Deadlines(t, s)
			dropTask6aQuotes(t, s)
			dropTask7aRefunds(t, s)
			dropTask5aPromotion(t, s)
			if err := s.DB().Exec("ALTER TABLE fulfillment_tasks DROP INDEX idx_lease_generation, DROP COLUMN generation, DROP COLUMN lease_owner, DROP COLUMN lease_until, DROP COLUMN effect_state, DROP COLUMN dependency_attempts, DROP COLUMN execution_payload").Error; err != nil {
				t.Fatal(err)
			}
			if count < 14 {
				for _, table := range []string{"mall_message_outbox", "mall_deadline_tasks", "mall_failed_messages", "mall_task_audits"} {
					if err := s.DB().Exec("DROP TABLE `" + table + "`").Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			if count == 9 {
				if err := s.DB().Exec("DROP TABLE seckill_outbox").Error; err != nil {
					t.Fatal(err)
				}
			}
			for run := 0; run < 2; run++ {
				output, writes, err := task2SQLScript(t, name)
				if err != nil {
					t.Fatalf("run %d: %v %s", run, err, output)
				}
				if run == 1 {
					if _, err := os.Stat(writes); !os.IsNotExist(err) {
						t.Fatalf("new layout attempted DDL: %v", err)
					}
				}
			}
			var columns int
			if err := s.DB().Raw("SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='fulfillment_tasks' AND column_name IN ('generation','lease_owner','lease_until','effect_state','dependency_attempts')").Scan(&columns).Error; err != nil {
				t.Fatal(err)
			}
			if columns != 5 {
				t.Fatalf("fence columns=%d", columns)
			}
		})
	}
}

func TestSchemaApplyActualSQLFourRoutesAndFailBeforeWrites(t *testing.T) {
	for _, count := range []int{0, 9, 10, 14, 16, 18, 20, 21, 22} {
		t.Run(fmt.Sprintf("route_%d", count), func(t *testing.T) {
			s, _, cleanup := storetest.New(t)
			defer cleanup()
			var name string
			if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
				t.Fatal(err)
			}
			if count < 22 {
				dropTask9b2aCutovers(t, s)
			}
			if count < 21 {
				dropTask9b1Deadlines(t, s)
			}
			if count < 20 {
				dropTask7aRefunds(t, s)
			}
			if count < 18 {
				dropTask6aQuotes(t, s)
			}
			if count < 16 {
				dropTask5aPromotion(t, s)
			}
			if count < 14 {
				for _, table := range []string{"mall_message_outbox", "mall_deadline_tasks", "mall_failed_messages", "mall_task_audits"} {
					if err := s.DB().Exec("DROP TABLE `" + table + "`").Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			if count < 10 {
				if err := s.DB().Exec("DROP TABLE seckill_outbox").Error; err != nil {
					t.Fatal(err)
				}
			}
			var activity uint64
			if count != 0 {
				if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,stock) VALUES (9113,1,0,'legacy preserved',100,1000)").Error; err != nil {
					t.Fatal(err)
				}
				if err := s.DB().Exec("INSERT INTO seckill_activities (goods_id,seckill_price_cent,total_stock,start_at,end_at,status) VALUES (9113,100,10,?,?,2)", time.Now().Add(-time.Hour), time.Now().Add(time.Hour)).Error; err != nil {
					t.Fatal(err)
				}
				if err := s.DB().Table("seckill_activities").Select("id").Scan(&activity).Error; err != nil {
					t.Fatal(err)
				}
			}
			if count == 0 {
				for _, table := range []string{"seckill_orders", "seckill_activities", "fulfillment_tasks", "payment_records", "mall_order_items", "mall_orders", "cart_items", "goods", "categories"} {
					if err := s.DB().Exec("DROP TABLE `" + table + "`").Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			for i := 0; i < 2; i++ {
				output, writes, err := task2SQLScript(t, name)
				if err != nil {
					t.Fatalf("actual route %d run %d: %v %s", count, i, err, output)
				}
				if count == 22 || i == 1 {
					if _, err := os.Stat(writes); !os.IsNotExist(err) {
						t.Fatalf("idempotent route attempted DDL: %v", err)
					}
				}
				var tables int64
				if err := s.DB().Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE()").Scan(&tables).Error; err != nil {
					t.Fatal(err)
				}
				if tables != 22 {
					t.Fatalf("actual tables=%d", tables)
				}
			}
			if activity != 0 {
				row, err := s.GetActivity(context.Background(), activity)
				if err != nil || row == nil {
					t.Fatalf("migration lost activity %v", err)
				}
			}
			// The additive file itself is safe to reapply in the selected schema.
			ddl, err := os.ReadFile(filepath.Join(repository(t), "scripts/alter-005-mall-message-tasks.sql"))
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range strings.Split(string(ddl), ";\n") {
				if strings.TrimSpace(statement) != "" {
					if err := s.DB().Exec(statement).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
	for _, count := range []int{9, 10} {
		t.Run(fmt.Sprintf("incompatible_old_%d", count), func(t *testing.T) {
			s, _, cleanup := storetest.New(t)
			defer cleanup()
			var name string
			if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
				t.Fatal(err)
			}
			dropTask9b2aCutovers(t, s)
			dropTask9b1Deadlines(t, s)
			dropTask6aQuotes(t, s)
			dropTask7aRefunds(t, s)
			dropTask5aPromotion(t, s)
			for _, table := range []string{"mall_message_outbox", "mall_deadline_tasks", "mall_failed_messages", "mall_task_audits"} {
				if err := s.DB().Exec("DROP TABLE `" + table + "`").Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := s.DB().Exec("ALTER TABLE seckill_outbox DROP INDEX idx_lease_generation, DROP COLUMN generation, DROP COLUMN lease_owner, DROP COLUMN lease_until, DROP COLUMN dependency_attempts").Error; err != nil {
				t.Fatal(err)
			}
			if count == 9 {
				if err := s.DB().Exec("DROP TABLE seckill_outbox").Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := s.DB().Exec("ALTER TABLE goods MODIFY stock BIGINT NOT NULL DEFAULT 0").Error; err != nil {
				t.Fatal(err)
			}
			output, writes, err := task2SQLScript(t, name)
			if err == nil || !strings.Contains(output, "不兼容") {
				t.Fatalf("bad old signature accepted: %v %s", err, output)
			}
			if _, err := os.Stat(writes); !os.IsNotExist(err) {
				t.Fatalf("incompatible old layout wrote: %v", err)
			}
			var actual int64
			if err := s.DB().Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE()").Scan(&actual).Error; err != nil {
				t.Fatal(err)
			}
			if actual != int64(count) {
				t.Fatal("tables changed before rejection")
			}
		})
	}
	for _, mutation := range []string{
		"ALTER TABLE mall_message_outbox MODIFY payload_raw JSON NOT NULL",
		"ALTER TABLE mall_message_outbox MODIFY generation INT UNSIGNED NOT NULL DEFAULT 0",
		"ALTER TABLE mall_message_outbox MODIFY event_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL",
		"ALTER TABLE mall_deadline_tasks DROP INDEX uk_order_type_version",
		"ALTER TABLE mall_failed_messages MODIFY body JSON NOT NULL",
		"ALTER TABLE mall_task_audits MODIFY from_generation INT UNSIGNED NOT NULL",
		"ALTER TABLE seckill_outbox MODIFY retry_count BIGINT NOT NULL DEFAULT 0",
		"ALTER TABLE mall_orders MODIFY current_quote_version BIGINT NOT NULL DEFAULT 0",
		"ALTER TABLE payment_records ALTER COLUMN quote_version SET DEFAULT 1",
		"ALTER TABLE mall_order_origins MODIFY promotion_version INT UNSIGNED NOT NULL",
		"ALTER TABLE mall_order_origins MODIFY event_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL",
		"ALTER TABLE mall_order_quotes DROP INDEX uk_order_version",
	} {
		t.Run(mutation, func(t *testing.T) {
			s, _, cleanup := storetest.New(t)
			defer cleanup()
			var name string
			if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Exec(mutation).Error; err != nil {
				t.Fatal(err)
			}
			output, writes, err := task2SQLScript(t, name)
			if err == nil || !strings.Contains(output, "不兼容") {
				t.Fatalf("incompatible accepted: %v %s", err, output)
			}
			if _, err := os.Stat(writes); !os.IsNotExist(err) {
				t.Fatalf("wrote before rejecting: %v", err)
			}
		})
	}
}

func TestSchemaFailedInboxAndAuditHistoryLayout(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	body := []byte{0, 255, '{', '!'}
	if err := s.DB().Exec("INSERT INTO mall_failed_messages (source,message_id,body,created_at,updated_at) VALUES (?,?,?,?,?)", "source", "id", body, 123, 123).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("INSERT INTO mall_failed_messages (source,message_id,body,created_at,updated_at) VALUES (?,?,?,?,?)", "source", "id", body, 123, 123).Error; err == nil {
		t.Fatal("inbox duplicate accepted")
	}
	var raw []byte
	if err := s.DB().Raw("SELECT body FROM mall_failed_messages").Row().Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(body) {
		t.Fatal("raw body not retained")
	}
	for generation := 0; generation < 2; generation++ {
		if err := s.DB().Exec("INSERT INTO mall_task_audits (source,message_id,from_generation,to_generation,operator,reason,error,created_at) VALUES (?,?,?,?,?,?,?,?)", "source", "id", generation, generation+1, "test", "reason", "error", 123).Error; err != nil {
			t.Fatal(err)
		}
	}
	var count int64
	if err := s.DB().Table("mall_task_audits").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatal("audit history overwritten")
	}
}

func TestSchemaApplyRejectsIncompatibleDatabaseDefaultsBeforeDDL(t *testing.T) {
	for _, count := range []int{0, 9, 10, 14, 16, 18, 20, 21, 22} {
		t.Run(fmt.Sprintf("existing_%d_tables", count), func(t *testing.T) {
			s, _, cleanup := storetest.New(t)
			defer cleanup()
			var name string
			if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
				t.Fatal(err)
			}
			if count < 22 {
				dropTask9b2aCutovers(t, s)
			}
			if count < 21 {
				dropTask9b1Deadlines(t, s)
			}
			if count < 20 {
				dropTask7aRefunds(t, s)
			}
			if count < 18 {
				dropTask6aQuotes(t, s)
			}
			if count < 16 {
				dropTask5aPromotion(t, s)
			}
			if count < 14 {
				for _, table := range []string{"mall_message_outbox", "mall_deadline_tasks", "mall_failed_messages", "mall_task_audits"} {
					if err := s.DB().Exec("DROP TABLE `" + table + "`").Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			if count == 0 {
				for _, table := range []string{"seckill_outbox", "seckill_orders", "seckill_activities", "fulfillment_tasks", "payment_records", "mall_order_items", "mall_orders", "cart_items", "goods", "categories"} {
					if err := s.DB().Exec("DROP TABLE `" + table + "`").Error; err != nil {
						t.Fatal(err)
					}
				}
			} else if count == 9 {
				if err := s.DB().Exec("DROP TABLE seckill_outbox").Error; err != nil {
					t.Fatal(err)
				}
			}
			// ALTER is fixture setup only; the script must reject rather than repair it.
			if err := s.DB().Exec("ALTER DATABASE `" + name + "` CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci").Error; err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			for _, dir := range []string{"scripts", "docs/spec", "deploy/compose", "bin"} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range []string{"scripts/schema-apply.sh", "scripts/alter-004-seckill-outbox.sql", "scripts/alter-005-mall-message-tasks.sql", "scripts/alter-006-order-task-execution.sql", "scripts/alter-007-goods-promotion.sql", "scripts/alter-008-order-quotes.sql", "scripts/alter-009-seckill-create-lease.sql", "scripts/alter-010-provider-refunds.sql", "scripts/alter-011-promotion-deadlines.sql", "scripts/alter-012-legacy-cutovers.sql", "docs/spec/db-schema.sql"} {
				data, err := os.ReadFile(filepath.Join(repository(t), file))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, file), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(root, "deploy/compose/.env"), []byte("MYSQL_ROOT_PASSWORD=fake-test-only\n"), 0600); err != nil {
				t.Fatal(err)
			}
			shim := `#!/usr/bin/env bash
exec "$TASK2_SCHEMA_TEST_BINARY" -test.run='^TestSchemaDockerSQLHelper$' -- "$@"
`
			if err := os.WriteFile(filepath.Join(root, "bin/docker"), []byte(shim), 0700); err != nil {
				t.Fatal(err)
			}
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			writes := filepath.Join(root, "writes")
			cmd := exec.Command("bash", filepath.Join(root, "scripts/schema-apply.sh"))
			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), "TASK2_SCHEMA_TEST_BINARY="+binary, "TASK2_SCHEMA_SQL_NAME="+name, "TASK2_SCHEMA_SQL_WRITES="+writes)
			output, runErr := cmd.CombinedOutput()
			if runErr == nil || !strings.Contains(string(output), "不兼容的 market 数据库默认字符集/排序规则") {
				t.Errorf("expected pre-DDL default rejection: err=%v output=%s", runErr, output)
			}
			if _, err := os.Stat(writes); !os.IsNotExist(err) {
				t.Errorf("DDL attempted on incompatible defaults: %v", err)
			}
			var actual, outbox int64
			if err := s.DB().Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE()").Scan(&actual).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='seckill_outbox'").Scan(&outbox).Error; err != nil {
				t.Fatal(err)
			}
			if actual != int64(count) || (count < 10 && outbox != 0) {
				t.Errorf("rejection wrote tables: total=%d want=%d outbox=%d", actual, count, outbox)
			}
			var defaults string
			if err := s.DB().Raw("SELECT CONCAT(default_character_set_name,':',default_collation_name) FROM information_schema.schemata WHERE schema_name=DATABASE()").Scan(&defaults).Error; err != nil {
				t.Fatal(err)
			}
			if defaults != "utf8mb4:utf8mb4_general_ci" {
				t.Errorf("implicit default repair: %s", defaults)
			}
		})
	}
}

// The authoritative DDL, the additive migration and the committed plan must
// describe the same outbox kind vocabulary, including the conflict-compensation
// kind. A silent divergence here would mislead operators about a durable row.
func TestOutboxKindCommentsStayConsistent(t *testing.T) {
	const want = "COMMENT '1 create_order 2 restock 3 conflict_compensate'"
	for _, name := range []string{"docs/spec/db-schema.sql", "scripts/alter-004-seckill-outbox.sql", "docs/superpowers/plans/2026-11-27-R4-秒杀系统.md"} {
		data, err := os.ReadFile(filepath.Join(repository(t), name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), want) {
			t.Errorf("%s does not document %q", name, want)
		}
	}
}

// These shell tests copy only Task 2 inputs into a disposable root and inject a
// fake docker executable. They never load deploy/compose/.env or invoke live docker.
func TestSchemaApplyRoutesAndCheckedFailures(t *testing.T) {
	cases := []struct {
		name, mode, route string
		success           bool
		utf8              bool
	}{
		{"fresh", "fresh", "full", true, false}, {"upgrade_nine", "nine", "alter4\nalter5\nalter6\nalter7\nalter8\nalter9\nalter10\nalter11\nalter12", true, false}, {"upgrade_ten", "ten", "alter5\nalter6\nalter7\nalter8\nalter9\nalter10\nalter11\nalter12", true, false}, {"verified_fourteen", "fourteen", "alter7\nalter8\nalter9\nalter10\nalter11\nalter12", true, false}, {"verified_sixteen", "sixteen", "alter8\nalter9\nalter10\nalter11\nalter12", true, false}, {"verified_eighteen", "eighteen", "alter10\nalter11\nalter12", true, false}, {"verified_twenty", "twenty", "alter11\nalter12", true, false}, {"verified_twentyone", "twentyone", "alter12", true, false}, {"verified_twentytwo", "twentytwo", "", true, false},
		{"partial", "partial", "", false, false}, {"incompatible_nine", "badnine", "", false, false}, {"incompatible_ten", "badten", "", false, false},
		{"mysql_failure_without_ERROR_text", "applyfail", "full", false, false}, {"query_failure", "queryfail", "", false, false},
		// Bash 3.2 + set -u + UTF-8 mis-parses an unbraced $var adjacent to a
		// full-width character. The diagnostic must survive, not "unbound variable".
		{"partial_utf8", "partial", "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{"scripts", "docs/spec", "deploy/compose", "bin"} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"scripts/schema-apply.sh", "scripts/alter-004-seckill-outbox.sql", "scripts/alter-005-mall-message-tasks.sql", "scripts/alter-006-order-task-execution.sql", "scripts/alter-007-goods-promotion.sql", "scripts/alter-008-order-quotes.sql", "scripts/alter-009-seckill-create-lease.sql", "scripts/alter-010-provider-refunds.sql", "scripts/alter-011-promotion-deadlines.sql", "scripts/alter-012-legacy-cutovers.sql", "docs/spec/db-schema.sql"} {
				data, err := os.ReadFile(filepath.Join(repository(t), name))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(root, "deploy/compose/.env"), []byte("MYSQL_ROOT_PASSWORD=fake-test-only\n"), 0600); err != nil {
				t.Fatal(err)
			}
			shim := `#!/usr/bin/env bash
set -eu
query=""
while [ "$#" -gt 0 ]; do
 if [ "$1" = "-e" ] && [ "$#" -gt 1 ] && [[ "$2" != MYSQL_PWD=* ]]; then query="$2"; break; fi
 shift
done
if [ -n "$query" ]; then
 case "$query" in
  'SELECT 1') printf '1\n';;
  *"column_name IN ('generation','lease_owner','lease_until','effect_state','dependency_attempts','execution_payload')"*)
   case "$MODE" in fourteen|sixteen|eighteen|twenty|twentyone|twentytwo) printf '6\n';; *) printf '0\n';; esac;;
  *"column_name IN ('generation','lease_owner','lease_until','dependency_attempts')"*)
   case "$MODE" in eighteen|twenty|twentyone|twentytwo|fresh) printf '4\n';; *) if [ -f "$LEASESTATE" ]; then printf '4\n'; else printf '0\n'; fi;; esac;;
  *"index_name='idx_lease_generation'"*)
   case "$MODE" in eighteen|twenty|twentyone|twentytwo|fresh) printf '2\n';; *) if [ -f "$LEASESTATE" ]; then printf '2\n'; else printf '0\n'; fi;; esac;;
  *"column_name IN ('sale_mode','sale_mode_version','active_promotion_id')"*)
   case "$MODE" in sixteen|eighteen|twenty|twentyone|twentytwo) printf '11\n';; *) if [ -f "$STATE" ] && [ "$(<$STATE)" = sixteen ] || [ -f "$STATE" ] && [ "$(<$STATE)" = eighteen ] || [ -f "$STATE" ] && [ "$(<$STATE)" = twenty ]; then printf '11\n'; else printf '0\n'; fi;; esac;;
  *"table_name IN ('mall_inventory_allocations','mall_inventory_returns')"*)
   case "$MODE" in sixteen|eighteen|twenty|twentyone|twentytwo) printf '2\n';; *) if [ -f "$STATE" ] && [ "$(<$STATE)" = sixteen ] || [ -f "$STATE" ] && [ "$(<$STATE)" = eighteen ] || [ -f "$STATE" ] && [ "$(<$STATE)" = twenty ]; then printf '2\n'; else printf '0\n'; fi;; esac;;
  *"column_name='current_quote_version'"*)
   case "$MODE" in eighteen|twenty|twentyone|twentytwo) printf '2\n';; *) if [ -f "$STATE" ] && [ "$(<$STATE)" = eighteen ] || [ -f "$STATE" ] && [ "$(<$STATE)" = twenty ]; then printf '2\n'; else printf '0\n'; fi;; esac;;
  *"table_name IN ('mall_order_origins','mall_order_quotes')"*)
   case "$MODE" in eighteen|twenty|twentyone|twentytwo) printf '2\n';; *) if [ -f "$STATE" ] && [ "$(<$STATE)" = eighteen ] || [ -f "$STATE" ] && [ "$(<$STATE)" = twenty ]; then printf '2\n'; else printf '0\n'; fi;; esac;;
  *"table_name IN ('mall_provider_refunds','mall_mock_provider_refunds')"*)
   case "$MODE" in twenty|twentyone|twentytwo|fresh) printf '2\n';; *) if [ -f "$REFUNDSTATE" ]; then printf '2\n'; else printf '0\n'; fi;; esac;;
  'SELECT COUNT(*) FROM information_schema.tables'*"mall_promotion_deadlines"*)
   case "$MODE" in twentyone|twentytwo|fresh) printf '1\n';; *) if [ -f "$DEADLINESTATE" ]; then printf '1\n'; else printf '0\n'; fi;; esac;;
  'SELECT COUNT(*) FROM information_schema.tables'*"mall_legacy_cutovers"*)
   case "$MODE" in twentytwo|fresh) printf '1\n';; *) if [ -f "$CUTOVERSTATE" ]; then printf '1\n'; else printf '0\n'; fi;; esac;;
  'SELECT COUNT(*) FROM information_schema.tables'*)
   [ "$MODE" != queryfail ] || exit 7
   if [ -f "$CUTOVERSTATE" ]; then printf '22\n'; elif [ -f "$DEADLINESTATE" ]; then printf '21\n'; elif [ -f "$REFUNDSTATE" ]; then printf '20\n'; elif [ -f "$STATE" ]; then case "$(<$STATE)" in four) printf '10\n';; sixteen) printf '16\n';; eighteen) printf '18\n';; twenty) printf '20\n';; *) printf '14\n';; esac; else
    case "$MODE" in fresh|applyfail) printf '0\n';; nine|badnine) printf '9\n';; ten|badten) printf '10\n';; fourteen) printf '14\n';; sixteen) printf '16\n';; eighteen) printf '18\n';; twenty) printf '20\n';; twentyone) printf '21\n';; twentytwo) printf '22\n';; partial) printf '4\n';; esac
   fi;;
  *"GROUP_CONCAT(name ORDER BY sort)"*) printf '精选,手机,服饰,穿搭,家居,福利\n';;
  *"COUNT(*) FROM market.categories"*) printf '6\n';;
  *"information_schema"*) case "$MODE" in badnine|badten) printf '0\n';; *) printf '1\n';; esac;;
  *) exit 8;;
 esac
else
 input="$(</dev/stdin)"
 if [[ "$input" == *'CREATE DATABASE'* ]]; then route=full; elif [[ "$input" == *'mall_legacy_cutovers'* ]]; then route=alter12; elif [[ "$input" == *'mall_promotion_deadlines'* ]]; then route=alter11; elif [[ "$input" == *'mall_provider_refunds'* ]]; then route=alter10; elif [[ "$input" == *'mall_inventory_allocations'* ]]; then route=alter7; elif [[ "$input" == *'mall_message_outbox'* ]]; then route=alter5; elif [[ "$input" == *'mall_order_origins'* ]]; then route=alter8; elif [[ "$input" == *'ALTER TABLE seckill_outbox'* ]]; then route=alter9; elif [[ "$input" == *'ADD COLUMN'* ]]; then route=alter6; else route=alter4; fi
 printf '%s\n' "$route" >> "$ROUTES"
 if [ "$MODE" = applyfail ]; then printf 'client disconnected\n' >&2; exit 9; fi
 case "$route" in alter7) printf 'sixteen\n' > "$STATE";; full) printf 'twentyone\n' > "$STATE"; printf 'x\n' > "$LEASESTATE"; printf 'x\n' > "$REFUNDSTATE"; printf 'x\n' > "$DEADLINESTATE"; printf 'x\n' > "$CUTOVERSTATE";; alter8) printf 'eighteen\n' > "$STATE";; alter9) printf 'x\n' > "$LEASESTATE";; alter10) printf 'x\n' > "$REFUNDSTATE";; alter11) printf 'x\n' > "$DEADLINESTATE";; alter12) printf 'x\n' > "$CUTOVERSTATE";; alter4) printf 'four\n' > "$STATE";; *) printf 'fourteen\n' > "$STATE";; esac
fi
`
			path := filepath.Join(root, "bin/docker")
			if err := os.WriteFile(path, []byte(shim), 0700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", filepath.Join(root, "scripts/schema-apply.sh"))
			routes := filepath.Join(root, "routes")
			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), "MODE="+tc.mode, "STATE="+filepath.Join(root, "state"), "LEASESTATE="+filepath.Join(root, "leasestate"), "REFUNDSTATE="+filepath.Join(root, "refundstate"), "DEADLINESTATE="+filepath.Join(root, "deadlinestate"), "CUTOVERSTATE="+filepath.Join(root, "cutoverstate"), "ROUTES="+routes)
			if tc.utf8 {
				cmd.Env = append(cmd.Env, "LC_ALL=en_US.UTF-8", "LANG=en_US.UTF-8")
			}
			output, err := cmd.CombinedOutput()
			if (err == nil) != tc.success {
				t.Fatalf("success want=%v err=%v output=%s", tc.success, err, output)
			}
			if tc.utf8 {
				if !strings.Contains(string(output), "部分或未知布局") || strings.Contains(string(output), "unbound variable") {
					t.Fatalf("UTF-8 diagnostic lost: %s", output)
				}
			}
			got, readErr := os.ReadFile(routes)
			if readErr != nil && !os.IsNotExist(readErr) {
				t.Fatal(readErr)
			}
			if strings.TrimSpace(string(got)) != tc.route {
				t.Fatalf("route=%q want=%q output=%s", got, tc.route, output)
			}
		})
	}
}

// Task7a: a partial additive provider-refund layout must fail closed before any
// DDL, exactly like the quote/lease layouts.
func TestSchemaTask7aPartialRefundLayoutRejectsBeforeWrites(t *testing.T) {
	for _, mutation := range []string{
		"DROP TABLE mall_mock_provider_refunds",
		"ALTER TABLE mall_provider_refunds DROP INDEX uk_provider_trade",
		"ALTER TABLE mall_provider_refunds MODIFY provider VARCHAR(16) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL",
		"ALTER TABLE mall_provider_refunds ALTER COLUMN status SET DEFAULT 2",
		"ALTER TABLE mall_mock_provider_refunds ENGINE=MyISAM",
	} {
		t.Run(mutation, func(t *testing.T) {
			s, _, cleanup := storetest.New(t)
			defer cleanup()
			var name string
			if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Exec(mutation).Error; err != nil {
				t.Fatal(err)
			}
			output, writes, err := task2SQLScript(t, name)
			if err == nil {
				t.Fatalf("partial refund layout accepted: %s", output)
			}
			if _, err := os.Stat(writes); !os.IsNotExist(err) {
				t.Fatalf("partial refund layout attempted writes: %v %s", err, output)
			}
		})
	}
}

// Task9b2a: a wrong/partial legacy-cutover shape must fail closed before any DDL,
// exactly like the other additive layouts. A plain DROP of the one table is a
// VALID old 21-table layout and must MIGRATE, not reject.
func TestSchemaTask9b2aPartialCutoverLayoutRejectsBeforeWrites(t *testing.T) {
	for _, mutation := range []string{
		"ALTER TABLE mall_legacy_cutovers MODIFY original_price_cent INT NOT NULL",
		"ALTER TABLE mall_legacy_cutovers DROP INDEX uk_activity, ADD KEY uk_activity (activity_id)",
		"ALTER TABLE mall_legacy_cutovers MODIFY kafka_topic VARCHAR(127) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL",
		"ALTER TABLE mall_legacy_cutovers DROP COLUMN kafka_group",
		"ALTER TABLE mall_legacy_cutovers ALTER COLUMN phase SET DEFAULT 2",
	} {
		t.Run(mutation, func(t *testing.T) {
			s, _, cleanup := storetest.New(t)
			defer cleanup()
			var name string
			if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Exec(mutation).Error; err != nil {
				t.Fatal(err)
			}
			output, writes, err := task2SQLScript(t, name)
			if err == nil {
				t.Fatalf("wrong cutover layout accepted: %s", output)
			}
			if _, err := os.Stat(writes); !os.IsNotExist(err) {
				t.Fatalf("wrong cutover layout attempted writes: %v %s", err, output)
			}
		})
	}
	// A legitimate old 21-table layout (cutover table absent) migrates to 22.
	t.Run("drop_table_migrates_valid_old21", func(t *testing.T) {
		s, _, cleanup := storetest.New(t)
		defer cleanup()
		var name string
		if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
			t.Fatal(err)
		}
		dropTask9b2aCutovers(t, s)
		for run := 0; run < 2; run++ {
			output, writes, err := task2SQLScript(t, name)
			if err != nil {
				t.Fatalf("old21 route run %d: %v %s", run, err, output)
			}
			if run == 1 {
				if _, err := os.Stat(writes); !os.IsNotExist(err) {
					t.Fatalf("migrated 22 route re-ran DDL: %v", err)
				}
			}
		}
		var tables int64
		if err := s.DB().Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE()").Scan(&tables).Error; err != nil {
			t.Fatal(err)
		}
		if tables != 22 {
			t.Fatalf("old21 migration tables=%d want 22", tables)
		}
	})
}

// Task9b1: a wrong/partial promotion-deadline shape must fail closed before any
// DDL, exactly like the refund/quote/lease layouts. A plain DROP of the one
// additive table is a VALID old 20-table layout and must MIGRATE, not reject.
func TestSchemaTask9b1PartialDeadlineLayoutRejectsBeforeWrites(t *testing.T) {
	for _, mutation := range []string{
		"ALTER TABLE mall_promotion_deadlines MODIFY due_at INT NOT NULL",
		"ALTER TABLE mall_promotion_deadlines DROP INDEX uk_activity_type_version, ADD KEY uk_activity_type_version (activity_id,task_type,promotion_version)",
		"ALTER TABLE mall_promotion_deadlines MODIFY task_type VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL",
		"ALTER TABLE mall_promotion_deadlines DROP COLUMN promotion_version",
	} {
		t.Run(mutation, func(t *testing.T) {
			s, _, cleanup := storetest.New(t)
			defer cleanup()
			var name string
			if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Exec(mutation).Error; err != nil {
				t.Fatal(err)
			}
			output, writes, err := task2SQLScript(t, name)
			if err == nil {
				t.Fatalf("wrong deadline layout accepted: %s", output)
			}
			if _, err := os.Stat(writes); !os.IsNotExist(err) {
				t.Fatalf("wrong deadline layout attempted writes: %v %s", err, output)
			}
		})
	}
	// A legitimate old 20-table layout (deadline table absent) migrates to 22.
	t.Run("drop_table_migrates_valid_old20", func(t *testing.T) {
		s, _, cleanup := storetest.New(t)
		defer cleanup()
		var name string
		if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
			t.Fatal(err)
		}
		dropTask9b2aCutovers(t, s)
		if err := s.DB().Exec("DROP TABLE mall_promotion_deadlines").Error; err != nil {
			t.Fatal(err)
		}
		for run := 0; run < 2; run++ {
			output, writes, err := task2SQLScript(t, name)
			if err != nil {
				t.Fatalf("old20 route run %d: %v %s", run, err, output)
			}
			if run == 1 {
				if _, err := os.Stat(writes); !os.IsNotExist(err) {
					t.Fatalf("migrated 21 route re-ran DDL: %v", err)
				}
			}
		}
		var tables int64
		if err := s.DB().Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE()").Scan(&tables).Error; err != nil {
			t.Fatal(err)
		}
		if tables != 22 {
			t.Fatalf("old20 migration tables=%d want 22", tables)
		}
	})
}

// Only random storetest-owned schemas call this old-layout fixture setup.
func dropTask9b2aCutovers(t *testing.T, s *store.Store) {
	t.Helper()
	if err := s.DB().Exec("DROP TABLE mall_legacy_cutovers").Error; err != nil {
		t.Fatal(err)
	}
}

func dropTask9b1Deadlines(t *testing.T, s *store.Store) {
	t.Helper()
	if err := s.DB().Exec("DROP TABLE mall_promotion_deadlines").Error; err != nil {
		t.Fatal(err)
	}
}

// Only random storetest-owned schemas call this old-layout fixture setup.
func dropTask7aRefunds(t *testing.T, s *store.Store) {
	t.Helper()
	for _, q := range []string{
		"DROP TABLE mall_mock_provider_refunds", "DROP TABLE mall_provider_refunds",
	} {
		if err := s.DB().Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func dropTask6aQuotes(t *testing.T, s *store.Store) {
	t.Helper()
	for _, q := range []string{
		"DROP TABLE mall_order_quotes", "DROP TABLE mall_order_origins",
		"ALTER TABLE mall_orders DROP COLUMN current_quote_version",
		"ALTER TABLE payment_records DROP COLUMN quote_version",
	} {
		if err := s.DB().Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
}

// TestTask9aFix1TestDSNBoundary proves the fixture boundary refuses unsafe
// endpoints without connecting, so a missing/default/live DSN can never create
// or drop a schema on the original instance.
func TestTask9aFix1TestDSNBoundary(t *testing.T) {
	for name, dsn := range map[string]string{
		"empty":          "",
		"default_3307":   "root:root@tcp(127.0.0.1:3307)/?parseTime=true",
		"live_market":    "root:root@tcp(127.0.0.1:23307)/market?parseTime=true",
		"ai_gateway":     "root:root@tcp(127.0.0.1:23307)/ai_gateway?parseTime=true",
		"remote_host":    "root:root@tcp(10.0.0.5:23307)/?parseTime=true",
		"low_port":       "root:root@tcp(127.0.0.1:6379)/?parseTime=true",
		"unix_socket":    "root:root@unix(/tmp/mysql.sock)/?parseTime=true",
		"named_other_db": "root:root@tcp(127.0.0.1:23307)/other?parseTime=true",
		"bad_dsn":        "not-a-dsn",
		"no_port":        "root:root@tcp(127.0.0.1)/?parseTime=true",
	} {
		t.Run(name, func(t *testing.T) {
			if err := storetest.ValidateTestDSN(dsn); err == nil {
				t.Fatalf("unsafe DSN accepted: %q", dsn)
			}
			opened := 0
			if _, err := storetest.CheckTestEndpoint(context.Background(), dsn, func(string) (*sql.DB, error) {
				opened++
				return nil, nil
			}); err == nil {
				t.Fatalf("unsafe endpoint accepted: %q", dsn)
			}
			if opened != 0 {
				t.Fatalf("refused endpoint opened a connection: %q", dsn)
			}
		})
	}
	for _, dsn := range []string{
		"root:root@tcp(127.0.0.1:23307)/?parseTime=true",
		"root:root@tcp(127.0.0.1:23307)/market_test_0123456789abcdef0123456789abcdef?parseTime=true",
		"root:root@tcp(localhost:26381)/?parseTime=true",
	} {
		if err := storetest.ValidateTestDSN(dsn); err != nil {
			t.Fatalf("valid private DSN refused: %q: %v", dsn, err)
		}
	}
	// A reachable-but-unowned endpoint fails closed before any schema work.
	if _, err := storetest.CheckTestEndpoint(context.Background(), "root:root@tcp(127.0.0.1:23307)/?parseTime=true", func(string) (*sql.DB, error) {
		return nil, errUnowned
	}); err == nil {
		t.Fatal("unowned endpoint accepted")
	}
}

var errUnowned = errors.New("unowned")

// Only random storetest-owned schemas call this old-layout fixture setup.
func dropTask5aPromotion(t *testing.T, s *store.Store) {
	t.Helper()
	for _, q := range []string{
		"DROP TABLE mall_inventory_returns", "DROP TABLE mall_inventory_allocations",
		"ALTER TABLE goods DROP COLUMN sale_mode,DROP COLUMN sale_mode_version,DROP COLUMN active_promotion_id",
		"ALTER TABLE seckill_activities DROP COLUMN policy_version,DROP COLUMN promotion_version,DROP COLUMN ordinary_price_cent,DROP COLUMN effective_deadline_ms,DROP COLUMN stop_at_ms,DROP COLUMN promotion_state,DROP COLUMN allocation_id,DROP COLUMN allocation_source",
	} {
		if err := s.DB().Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
}
