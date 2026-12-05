package observability

import "context"

type requestIDKey struct{}

// WithRequestID attaches a request id to ctx.
//
// A request id and a trace id answer different questions. The request id names
// one client request and stays the same when that request is retried; the
// trace id names a causal chain and a retry is a new chain unless the retry is
// deliberately linked. Code that needs "which request was this" reads the
// request id; code that needs "what caused this" reads the span context.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID returns the request id attached to ctx, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}
