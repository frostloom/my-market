package seckill

import (
	"errors"
	"strings"
)

// Managed ingress policy (SECKILL_MANAGED_INGRESS). It is an explicit API-side
// switch, off by default. Turning it on is only a declaration: the API startup
// must also prove the RocketMQ transport, the complete managed SQL/quote layout,
// an injected promotion Redis and healthy business dependencies before any
// policy2 reservation can be served. The consumer's SECKILL_MANAGED_TASKS switch
// is separate and never opens this ingress by itself.
const EnvManagedIngress = "SECKILL_MANAGED_INGRESS"

const (
	ManagedIngressOff = "off"
	ManagedIngressOn  = "on"
)

// ParseManagedIngress validates the switch before any dependency is opened. An
// absent value is off; any value other than off/on is a startup error.
func ParseManagedIngress(getenv func(string) string) (bool, error) {
	switch value := strings.TrimSpace(getenv(EnvManagedIngress)); value {
	case "", ManagedIngressOff:
		return false, nil
	case ManagedIngressOn:
		return true, nil
	default:
		return false, errors.New("SECKILL_MANAGED_INGRESS must be off|on")
	}
}

// ValidateManagedIngressStartup enforces the complete enabling precondition. It
// is called once before the API listener starts; enabling without the RocketMQ
// transport, the injected promotion Redis, the complete quote+lease layout or a
// healthy dependency probe is refused instead of running a partial feature.
func ValidateManagedIngressStartup(enabled bool, transport string, redisInjected bool, layoutErr, dependencyErr error) error {
	if !enabled {
		return nil
	}
	if transport != "rocketmq" {
		return errors.New("SECKILL_MANAGED_INGRESS=on requires SECKILL_TRANSPORT=rocketmq")
	}
	if !redisInjected {
		return errors.New("SECKILL_MANAGED_INGRESS=on requires an injected promotion Redis")
	}
	if layoutErr != nil {
		return layoutErr
	}
	if dependencyErr != nil {
		return dependencyErr
	}
	return nil
}
