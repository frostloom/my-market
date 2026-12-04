package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"github.com/go-sql-driver/mysql"
	mysqlgorm "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This internal seam test creates only its own random schema; real public API
// behavior fixtures live in external promotion_test.go to avoid import cycles.
func TestTask5aPrepareIntentReplayImmutable(t *testing.T) {
	dsn := os.Getenv("SECKILL_TEST_MYSQL_DSN")
	if dsn == "" {
		dsn = "root:root@tcp(127.0.0.1:3307)/?parseTime=true"
	}
	cfg, e := mysql.ParseDSN(dsn)
	if e != nil {
		t.Fatal("invalid test DSN")
	}
	cfg.DBName = ""
	cfg.MultiStatements = true
	cfg.ParseTime = true
	admin, e := sql.Open("mysql", cfg.FormatDSN())
	if e != nil {
		t.Fatal(e)
	}
	defer admin.Close()
	var suffix [16]byte
	if _, e := rand.Read(suffix[:]); e != nil {
		t.Fatal(e)
	}
	name := "market_test_" + hex.EncodeToString(suffix[:])
	defer func() {
		if _, e := admin.Exec("DROP DATABASE IF EXISTS `" + name + "`"); e != nil {
			t.Error(e)
		}
	}()
	raw, e := os.ReadFile(filepath.Join("../../../../docs/spec/db-schema.sql"))
	if e != nil {
		t.Fatal(e)
	}
	ddl := strings.ReplaceAll(string(raw), "`market`", "`"+name+"`")
	if _, e := admin.Exec(ddl); e != nil {
		t.Fatal(e)
	}
	cfg.DBName = name
	db, e := gorm.Open(mysqlgorm.New(mysqlgorm.Config{DSN: cfg.FormatDSN()}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if e != nil {
		t.Fatal(e)
	}
	p := PreparePayload{SchemaVersion: 1, ActivityID: 1, GoodsID: 2, AllocationID: 3, AllocationSource: "finite_goods", Quantity: 7, OrdinaryPriceCent: 100, SeckillPriceCent: 80, StartAtMs: 1, EndAtMs: 2, EffectiveDeadlineMs: 2, PromotionVersion: 1, ItemType: 1, Operator: "merchant"}
	write := func(p PreparePayload, at int64) error {
		return db.WithContext(context.Background()).Transaction(func(tx *gorm.DB) error { return enqueuePrepareTx(tx, p, at) })
	}
	if e := write(p, time.Now().UnixMilli()); e != nil {
		t.Fatal(e)
	}
	var before []byte
	if e := db.Table("mall_message_outbox").Select("payload_raw").Row().Scan(&before); e != nil {
		t.Fatal(e)
	}
	if e := write(p, time.Now().Add(time.Second).UnixMilli()); e != nil {
		t.Fatalf("identical replay: %v", e)
	}
	p.Quantity = 8
	if e := write(p, time.Now().UnixMilli()); e == nil {
		t.Fatal("changed quantity replay accepted")
	}
	var after []byte
	if e := db.Table("mall_message_outbox").Select("payload_raw").Row().Scan(&after); e != nil {
		t.Fatal(e)
	}
	if string(before) != string(after) {
		t.Fatal("accepted payload mutated")
	}
	pool, e := db.DB()
	if e != nil {
		t.Fatal(e)
	}
	pool.Close()
}
