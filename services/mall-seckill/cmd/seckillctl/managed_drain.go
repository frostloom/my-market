package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/go-sql-driver/mysql"
)

type managedDrainOperations interface {
	ManagedDrainCounts(context.Context) (store.ManagedDrainCounts, error)
}

type managedDrainOpener func(context.Context, func(string) string) (managedDrainOperations, func() error, error)

type managedDrainStatus struct {
	ManagedIngress   string `json:"managed_ingress"`
	UnfinishedOutbox int64  `json:"unfinished_outbox"`
	PendingTickets   int64  `json:"pending_tickets"`
	Ready            bool   `json:"ready"`
}

func isManagedDrainCommand(args []string) bool {
	return len(args) > 0 && args[0] == "managed-drain"
}

func runManagedDrainCLI(ctx context.Context, args []string, getenv func(string) string,
	open managedDrainOpener, out, errOut io.Writer) int {
	fail := func(message string) int {
		_, _ = fmt.Fprintln(errOut, message)
		return 2
	}
	if len(args) != 0 {
		return fail("usage: seckillctl managed-drain")
	}
	managedEnabled, err := seckill.ParseManagedIngress(getenv)
	if err != nil {
		return fail("SECKILL_MANAGED_INGRESS must be off|on")
	}
	ingress := seckill.ManagedIngressOff
	if managedEnabled {
		ingress = seckill.ManagedIngressOn
	}
	ops, close, err := open(ctx, getenv)
	if err != nil {
		return fail("managed drain preflight initialization failed")
	}
	counts, readErr := ops.ManagedDrainCounts(ctx)
	closeErr := close()
	if readErr != nil || closeErr != nil {
		return fail("managed drain preflight failed; no success counts available")
	}
	status := managedDrainStatus{
		ManagedIngress:   ingress,
		UnfinishedOutbox: counts.UnfinishedOutbox,
		PendingTickets:   counts.PendingTickets,
		Ready:            !managedEnabled && counts.UnfinishedOutbox == 0 && counts.PendingTickets == 0,
	}
	if err := json.NewEncoder(out).Encode(status); err != nil {
		return fail("managed drain preflight output failed")
	}
	if !status.Ready {
		return 1
	}
	return 0
}

func openManagedDrainConfigured(_ context.Context, getenv func(string) string) (managedDrainOperations, func() error, error) {
	dsn := getenv("MARKET_MYSQL_DSN")
	if dsn == "" {
		return nil, nil, errors.New("MARKET_MYSQL_DSN is required")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, nil, errors.New("MARKET_MYSQL_DSN invalid")
	}
	for _, d := range []*time.Duration{&cfg.Timeout, &cfg.ReadTimeout, &cfg.WriteTimeout} {
		if *d <= 0 || *d > 2*time.Second {
			*d = 2 * time.Second
		}
	}
	s, err := store.OpenStore(cfg.FormatDSN())
	if err != nil {
		return nil, nil, errors.New("SQL initialization failed")
	}
	return s, s.Close, nil
}
