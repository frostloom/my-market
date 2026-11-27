package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/tools/internal/r4verify"
)

type Buyer struct {
	Tenant, User, Key, Session uint64
	Token, Hash                string
}
type Fixtures struct {
	Run       string
	Buyers    []Buyer
	resources *r4verify.Resources
}

func validateDSN(dsn, db string, port int) error { return r4verify.ValidateDSN(dsn, db, port) }
func provision(ctx context.Context, r *r4verify.Resources, n int) (*Fixtures, error) {
	var nonce [8]byte
	if _, e := rand.Read(nonce[:]); e != nil {
		return nil, e
	}
	f := &Fixtures{Run: "r4load-" + hex.EncodeToString(nonce[:]), resources: r}
	tx, e := r.SQL.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	stmts := make([]*sql.Stmt, 4)
	for i, q := range []string{"INSERT INTO tenants(name) VALUES(?)", "INSERT INTO portal_users(username,password_hash,tenant_id,status,created_at) VALUES(?,'!unusable-load-fixture',?,0,NOW(3))", "INSERT INTO api_keys(tenant_id,key_hash,key_prefix,name,expires_at) VALUES(?,?,'session','__browser_session',DATE_ADD(NOW(3),INTERVAL 2 HOUR))", "INSERT INTO portal_sessions(user_id,api_key_id,created_at) VALUES(?,?,NOW(3))"} {
		stmts[i], e = tx.PrepareContext(ctx, q)
		if e != nil {
			return nil, e
		}
		defer stmts[i].Close()
	}
	insert := func(s *sql.Stmt, args ...any) (uint64, error) {
		v, e := s.ExecContext(ctx, args...)
		if e != nil {
			return 0, e
		}
		id, e := v.LastInsertId()
		return uint64(id), e
	}
	for i := 0; i < n; i++ {
		var raw [32]byte
		if _, e = rand.Read(raw[:]); e != nil {
			return nil, e
		}
		b := Buyer{Token: hex.EncodeToString(raw[:])}
		hash := sha256.Sum256([]byte(b.Token))
		b.Hash = hex.EncodeToString(hash[:])
		name := fmt.Sprintf("%s-%d", f.Run, i)
		if b.Tenant, e = insert(stmts[0], "account:"+name); e != nil {
			return nil, e
		}
		if b.User, e = insert(stmts[1], name, b.Tenant); e != nil {
			return nil, e
		}
		if b.Key, e = insert(stmts[2], b.Tenant, b.Hash); e != nil {
			return nil, e
		}
		if b.Session, e = insert(stmts[3], b.User, b.Key); e != nil {
			return nil, e
		}
		f.Buyers = append(f.Buyers, b)
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return f, nil
}
func (f *Fixtures) cleanup(ctx context.Context) error {
	tx, e := f.resources.SQL.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var keys []string
	for _, b := range f.Buyers {
		for _, q := range []struct {
			s    string
			args []any
		}{
			{"DELETE FROM portal_sessions WHERE id=? AND user_id=? AND api_key_id=?", []any{b.Session, b.User, b.Key}},
			{"DELETE FROM api_keys WHERE id=? AND tenant_id=? AND key_hash=? AND name='__browser_session'", []any{b.Key, b.Tenant, b.Hash}},
			{"DELETE FROM portal_users WHERE id=? AND tenant_id=? AND username LIKE ?", []any{b.User, b.Tenant, f.Run + "-%"}},
			{"DELETE FROM tenants WHERE id=? AND name LIKE ?", []any{b.Tenant, "account:" + f.Run + "-%"}},
		} {
			if _, e = tx.ExecContext(ctx, q.s, q.args...); e != nil {
				return e
			}
		}
		keys = append(keys, fmt.Sprintf("mall:rl:tenant:%d", b.Tenant), fmt.Sprintf("seckill:tb:{%d}", b.Tenant), "billing:auth:v1:"+b.Hash, "billing:auth:revision:"+b.Hash, fmt.Sprintf("billing:balance:%d", b.Tenant))
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	for i := 0; i < len(keys); i += 500 {
		end := i + 500
		if end > len(keys) {
			end = len(keys)
		}
		if e = f.resources.Redis.Del(ctx, keys[i:end]...).Err(); e != nil {
			return e
		}
	}
	return nil
}
func verify(ctx context.Context, r *r4verify.Resources, activity uint64, out []Outcome) (*DBVerification, error) {
	check := func() (*DBVerification, error) {
		v := &DBVerification{}
		for _, q := range []struct {
			s    string
			dest *int
		}{
			{"SELECT COUNT(*) FROM market.mall_orders o JOIN market.seckill_orders s ON s.voucher_no=o.order_no WHERE s.activity_id=? AND o.kind=3", &v.Orders},
			{"SELECT COUNT(*) FROM market.seckill_orders WHERE activity_id=?", &v.Tickets},
			{"SELECT COUNT(DISTINCT tenant_id) FROM market.seckill_orders WHERE activity_id=?", &v.UniqueTenants},
			{"SELECT sold_stock FROM market.seckill_activities WHERE id=?", &v.Counter},
			{"SELECT COUNT(*) FROM market.seckill_outbox b JOIN market.seckill_orders s ON b.voucher_no=s.voucher_no WHERE s.activity_id=? AND b.status=3", &v.Quarantines},
			{"SELECT COUNT(*) FROM market.seckill_outbox b JOIN market.seckill_orders s ON b.voucher_no=s.voucher_no WHERE s.activity_id=? AND b.status<>2", &v.Unfinished},
		} {
			if e := r.SQL.QueryRowContext(ctx, q.s, activity).Scan(q.dest); e != nil {
				return nil, errors.New("SQL verification query failed")
			}
		}
		var e error
		v.Stock, e = r.Redis.Get(ctx, fmt.Sprintf("seckill:stock:%d", activity)).Int()
		if e != nil {
			return nil, e
		}
		seen := map[string]bool{}
		for _, o := range out {
			if o.Status != 202 || o.NetworkError != "" {
				continue
			}
			if seen[o.Voucher] {
				continue
			}
			seen[o.Voucher] = true
			var n int
			if e = r.SQL.QueryRowContext(ctx, "SELECT COUNT(*) FROM market.mall_orders o JOIN market.seckill_orders s ON s.voucher_no=o.order_no WHERE s.activity_id=? AND s.voucher_no=? AND s.tenant_id=? AND o.tenant_id=s.tenant_id AND o.kind=3", activity, o.Voucher, o.Tenant).Scan(&n); e != nil {
				return nil, e
			}
			v.AcceptedMatches += n
		}
		v.Pass = v.Orders == 100 && v.Tickets == 100 && v.UniqueTenants == 100 && v.Counter == 100 && v.Stock == 0 && v.Quarantines == 0 && v.Unfinished == 0 && v.AcceptedMatches == 100
		return v, nil
	}
	var last *DBVerification
	for i := 0; i < 5; i++ {
		v, e := check()
		if e != nil {
			return nil, e
		}
		last = v
		if v.Pass || v.Quarantines > 0 {
			return v, nil
		}
		if i < 4 {
			select {
			case <-ctx.Done():
				return last, ctx.Err()
			case <-time.After(30 * time.Second):
			}
		}
	}
	return last, nil
}
