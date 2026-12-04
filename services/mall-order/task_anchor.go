package main

import (
	"context"
	"errors"
)

// The RPC supplies an untrusted business anchor. Compare it inside the existing
// order->task locked claim transaction, not with a racy server-side pre-read.
type orderTaskAnchorKey struct{}

var errTaskAnchor = errors.New("order task aggregate does not match durable anchor")

func anchoredTaskContext(ctx context.Context, aggregate string) context.Context {
	return context.WithValue(ctx, orderTaskAnchorKey{}, aggregate)
}
func checkTaskAnchor(ctx context.Context, orderNo string) error {
	if aggregate, required := ctx.Value(orderTaskAnchorKey{}).(string); required && aggregate != orderNo {
		return errTaskAnchor
	}
	return nil
}
