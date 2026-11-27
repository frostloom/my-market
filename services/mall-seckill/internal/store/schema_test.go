package store_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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

func TestSchemaBootstrapAndAdditiveMigration(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	var tables, categories int64
	if err := s.DB().Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE()").Scan(&tables).Error; err != nil {
		t.Fatal(err)
	}
	if tables != 10 {
		t.Fatalf("bootstrap tables=%d want=10", tables)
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
	// An incompatible column must be rejected by the exact same predicate.
	if err := s.DB().Exec("ALTER TABLE seckill_outbox MODIFY retry_count BIGINT NOT NULL DEFAULT 0").Error; err != nil {
		t.Fatal(err)
	}
	line := strings.Split(script[start+len("LAYOUT'\n"):end], "\n")
	parts := strings.Split(line[len(line)-1], "|")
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

// These shell tests copy only Task 2 inputs into a disposable root and inject a
// fake docker executable. They never load deploy/compose/.env or invoke live docker.
func TestSchemaApplyRoutesAndCheckedFailures(t *testing.T) {
	cases := []struct {
		name, mode, route string
		success           bool
	}{
		{"fresh", "fresh", "full", true}, {"upgrade_nine", "nine", "alter", true}, {"verified_ten", "ten", "", true},
		{"partial", "partial", "", false}, {"incompatible_nine", "badnine", "", false}, {"incompatible_ten", "badten", "", false},
		{"mysql_failure_without_ERROR_text", "applyfail", "full", false}, {"query_failure", "queryfail", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{"scripts", "docs/spec", "deploy/compose", "bin"} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"scripts/schema-apply.sh", "scripts/alter-004-seckill-outbox.sql", "docs/spec/db-schema.sql"} {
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
  'SELECT COUNT(*) FROM information_schema.tables'*)
   [ "$MODE" != queryfail ] || exit 7
   if [ -f "$STATE" ]; then printf '10\n'; else
    case "$MODE" in fresh|applyfail) printf '0\n';; nine|badnine) printf '9\n';; ten|badten) printf '10\n';; partial) printf '4\n';; esac
   fi;;
  *"GROUP_CONCAT(name ORDER BY sort)"*) printf '精选,手机,服饰,穿搭,家居,福利\n';;
  *"COUNT(*) FROM market.categories"*) printf '6\n';;
  *"information_schema"*) case "$MODE" in badnine|badten) printf '0\n';; *) printf '1\n';; esac;;
  *) exit 8;;
 esac
else
 input="$(</dev/stdin)"
 if [[ "$input" == *'CREATE DATABASE'* ]]; then route=full; else route=alter; fi
 printf '%s\n' "$route" >> "$ROUTES"
 if [ "$MODE" = applyfail ]; then printf 'client disconnected\n' >&2; exit 9; fi
 : > "$STATE"
fi
`
			path := filepath.Join(root, "bin/docker")
			if err := os.WriteFile(path, []byte(shim), 0700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", filepath.Join(root, "scripts/schema-apply.sh"))
			routes := filepath.Join(root, "routes")
			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), "MODE="+tc.mode, "STATE="+filepath.Join(root, "state"), "ROUTES="+routes)
			output, err := cmd.CombinedOutput()
			if (err == nil) != tc.success {
				t.Fatalf("success want=%v err=%v output=%s", tc.success, err, output)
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
