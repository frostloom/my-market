// Package r4verify restricts verification writes to a marked, private project.
package r4verify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
)

const Owner = "task9-020a775-r4-seckill"
const Project = "my-market-r4-verify"

func ValidateDSN(dsn, db string, port int) error {
	c, e := mysql.ParseDSN(dsn)
	if e != nil {
		return errors.New("invalid verification DSN")
	}
	if port < 20000 || port > 65535 || port == 29092 {
		return errors.New("verification port must be private")
	}
	host, p, e := net.SplitHostPort(c.Addr)
	if e != nil || c.Net != "tcp" || host != "127.0.0.1" || p != strconv.Itoa(port) || c.DBName != db {
		return errors.New("refusing non-private verification database")
	}
	return nil
}

type Resources struct {
	SQL   *sql.DB
	Redis *redis.Client
}

func Open(ctx context.Context) (*Resources, error) {
	if os.Getenv("R4_VERIFY_PROJECT") != Project {
		return nil, errors.New("R4_VERIFY_PROJECT must identify private project")
	}
	port := 23307
	if p := os.Getenv("R4_SQL_PORT"); p != "" {
		v, e := strconv.Atoi(p)
		if e != nil {
			return nil, e
		}
		port = v
	}
	dsn := os.Getenv("R4_VERIFY_DSN")
	if e := ValidateDSN(dsn, "ai_gateway", port); e != nil {
		return nil, e
	}
	c, _ := mysql.ParseDSN(dsn)
	c.ParseTime = true
	c.Timeout = 3 * time.Second
	c.ReadTimeout = 10 * time.Second
	c.WriteTimeout = 10 * time.Second
	db, e := sql.Open("mysql", c.FormatDSN())
	if e != nil {
		return nil, errors.New("verification SQL open failed")
	}
	fail := func(e error) (*Resources, error) { db.Close(); return nil, e }
	var owner string
	if e = db.QueryRowContext(ctx, "SELECT owner FROM r4_verification_ownership WHERE project = ?", Project).Scan(&owner); e != nil || owner != Owner {
		return fail(errors.New("verification SQL ownership marker missing/mismatched"))
	}
	addr := os.Getenv("R4_REDIS_ADDR")
	redisPort := 26381
	if p := os.Getenv("R4_REDIS_PORT"); p != "" {
		v, e := strconv.Atoi(p)
		if e != nil {
			return fail(e)
		}
		redisPort = v
	}
	if redisPort < 20000 || redisPort > 65535 || addr != fmt.Sprintf("127.0.0.1:%d", redisPort) {
		return fail(errors.New("refusing non-private verification Redis"))
	}
	r := redis.NewClient(&redis.Options{Addr: addr, DialTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, MaxRetries: -1})
	marker, e := r.Get(ctx, "r4:verification:owner").Result()
	if e != nil || marker != Owner {
		r.Close()
		return fail(errors.New("verification Redis ownership marker missing/mismatched"))
	}
	return &Resources{db, r}, nil
}
func (r *Resources) Close() error { return errors.Join(r.SQL.Close(), r.Redis.Close()) }
