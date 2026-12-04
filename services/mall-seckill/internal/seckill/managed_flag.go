package seckill

import (
	"errors"
	"strings"
)

// Managed task policy (SECKILL_MANAGED_TASKS). It is an explicit, deployment-wide
// switch that is off by default. When on, the consumer additionally requires the
// RocketMQ transport, the real quote+lease schema layout and an injected managed
// promotion Redis. The public policy2 producer/Reserve path stays frozen.
const EnvManagedTasks = "SECKILL_MANAGED_TASKS"

const (
	ManagedTasksOff = "off"
	ManagedTasksOn  = "on"
)

// ParseManagedTasks validates the switch before any dependency is opened. An
// absent value is off; any value other than off/on is a startup error.
func ParseManagedTasks(getenv func(string) string) (bool, error) {
	switch value := strings.TrimSpace(getenv(EnvManagedTasks)); value {
	case "", ManagedTasksOff:
		return false, nil
	case ManagedTasksOn:
		return true, nil
	default:
		return false, errors.New("SECKILL_MANAGED_TASKS must be off|on")
	}
}

// ValidateManagedTasksStartup enforces the complete enabling precondition. It is
// called once at startup, before the worker loops begin. Enabling without the
// RocketMQ transport, the managed Redis dependency or the real quote+lease layout
// is refused instead of silently running a partial feature.
func ValidateManagedTasksStartup(enabled bool, transport string, redisInjected bool, layoutErr error) error {
	if !enabled {
		return nil
	}
	if transport != "rocketmq" {
		return errors.New("SECKILL_MANAGED_TASKS=on requires SECKILL_TRANSPORT=rocketmq")
	}
	if !redisInjected {
		return errors.New("SECKILL_MANAGED_TASKS=on requires an injected managed promotion Redis")
	}
	if layoutErr != nil {
		return layoutErr
	}
	return nil
}
