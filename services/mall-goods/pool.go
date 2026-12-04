package main

import (
	"database/sql"
	"fmt"
	"strconv"
	"time"
)

type goodsPoolConfig struct {
	maxOpen, maxIdle int
	lifetime         time.Duration
}

func goodsPoolConfigFromEnv(lookup func(string) (string, bool)) (goodsPoolConfig, error) {
	c := goodsPoolConfig{maxOpen: 20, maxIdle: 20, lifetime: 5 * time.Minute}
	for _, setting := range []struct {
		name   string
		target *int
	}{
		{"GOODS_MYSQL_MAX_OPEN_CONNS", &c.maxOpen},
		{"GOODS_MYSQL_MAX_IDLE_CONNS", &c.maxIdle},
	} {
		raw, present := lookup(setting.name)
		if !present {
			continue
		}
		// Accept decimal digits only: no whitespace, signs, empty or overflow.
		if raw == "" {
			return c, fmt.Errorf("mall-goods: invalid %s", setting.name)
		}
		for _, ch := range raw {
			if ch < '0' || ch > '9' {
				return c, fmt.Errorf("mall-goods: invalid %s", setting.name)
			}
		}
		value, err := strconv.Atoi(raw)
		if err != nil {
			return c, fmt.Errorf("mall-goods: invalid %s", setting.name)
		}
		*setting.target = value
	}
	if c.maxOpen <= 0 || c.maxIdle > c.maxOpen {
		return c, fmt.Errorf("mall-goods: SQL pool requires positive open and 0 <= idle <= open")
	}
	return c, nil
}

// Configure the already opened pool before any ping or GORM initialization SQL.
func initializeGoodsPool(db *sql.DB, c goodsPoolConfig) error {
	db.SetMaxOpenConns(c.maxOpen)
	db.SetMaxIdleConns(c.maxIdle)
	db.SetConnMaxLifetime(c.lifetime)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return fmt.Errorf("mall-goods: ping mysql failed")
	}
	return nil
}
