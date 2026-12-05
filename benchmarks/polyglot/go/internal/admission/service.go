// Package admission implements the lua_admission scenario against the shared
// reserve.lua. It owns no product code: the script is the contract, and this
// service only marshals requests into it and maps its reply back.
package admission

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	benchv1 "github.com/frostloom/my-market/benchmarks/polyglot/gen"
)

// Config is everything the service needs. Prefix is the benchmark's Redis key
// prefix, so the service can never address a product key.
type Config struct {
	Redis  redis.Cmdable
	Lua    string
	Prefix string
}

type Service struct {
	rdb    redis.Cmdable
	script *redis.Script
	prefix string
}

// New compiles the shared script once. An empty script is an error rather than
// a silent no-op: a service that cannot reserve would report meaningless
// throughput.
func New(cfg Config) (*Service, error) {
	if cfg.Redis == nil {
		return nil, errors.New("admission: redis required")
	}
	if cfg.Lua == "" {
		return nil, errors.New("admission: lua script required")
	}
	if cfg.Prefix == "" {
		return nil, errors.New("admission: key prefix required")
	}
	return &Service{rdb: cfg.Redis, script: redis.NewScript(cfg.Lua), prefix: cfg.Prefix}, nil
}

// Reserve runs the shared Lua and maps its {code, remain, voucher} reply to the
// proto type. The script decides every outcome; this method never reinterprets
// a code.
func (s *Service) Reserve(ctx context.Context, req *benchv1.ReserveRequest) (*benchv1.ReserveReply, error) {
	if req.GetRequestId() == "" {
		return nil, errors.New("admission: request_id required")
	}
	if req.GetActivityId() == 0 || req.GetTenantId() == 0 {
		return nil, errors.New("admission: activity_id and tenant_id required")
	}
	id := req.GetActivityId()
	keys := []string{
		s.prefix + "stock:" + strconv.FormatUint(id, 10),
		s.prefix + "buyer:" + strconv.FormatUint(id, 10),
		s.prefix + "meta:" + strconv.FormatUint(id, 10),
		s.prefix + "req:" + strconv.FormatUint(id, 10),
		s.prefix + "seq:" + strconv.FormatUint(id, 10),
	}
	vals, err := s.script.Run(ctx, s.rdb, keys,
		req.GetTenantId(), req.GetRequestId(), time.Now().UnixMilli()).Result()
	if err != nil {
		return nil, fmt.Errorf("admission: run script: %w", err)
	}
	arr, ok := vals.([]any)
	if !ok || len(arr) != 4 {
		return nil, fmt.Errorf("admission: unexpected script reply %T", vals)
	}
	code, ok := toInt64(arr[0])
	if !ok {
		return nil, fmt.Errorf("admission: unexpected code %T", arr[0])
	}
	remain, ok := toInt64(arr[1])
	if !ok {
		return nil, fmt.Errorf("admission: unexpected remain %T", arr[1])
	}
	voucher, _ := arr[2].(string)
	replayed, ok := toInt64(arr[3])
	if !ok {
		return nil, fmt.Errorf("admission: unexpected replay flag %T", arr[3])
	}

	reply := &benchv1.ReserveReply{
		Code:     benchv1.ReserveCode(code),
		Remain:   int32(remain),
		Voucher:  voucher,
		Replayed: replayed == 1,
	}
	return reply, nil
}

func toInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}
