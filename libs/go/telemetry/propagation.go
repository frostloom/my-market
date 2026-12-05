// Package telemetry carries distributed trace context across HTTP and gRPC.
//
// The rule this package exists to hold: a request that already has a trace
// keeps it. W3C traceparent is the wire format, so a span started in one
// service continues the same trace in the next, and a Java service and a Go
// service appear in one trace without either knowing the other's internals.
//
// The request id is not the trace id. A request id names one client request
// and is stable across retries of that request; a trace id names a causal
// chain and changes when the work is re-driven. They travel together and must
// not be substituted for one another.
package telemetry

import (
	"context"
	"net/http"

	"go.opentelemetry.io/otel/propagation"
)

type serviceNameKey struct{}

// ServicePropagator is a W3C propagator that also records which service it
// belongs to, so middleware can read the name from the extracted context
// instead of threading a second parameter through every call.
type ServicePropagator struct {
	propagation.TextMapPropagator
	serviceName string
}

// Propagator returns the W3C trace-context propagator for one service.
//
// The returned value is not installed as the process-wide default. A library
// that sets the global propagator changes the behaviour of every other
// package in the process, including ones that deliberately chose a different
// one; callers that want a global can set it themselves.
func Propagator(serviceName string) ServicePropagator {
	return ServicePropagator{
		TextMapPropagator: propagation.NewCompositeTextMapPropagator(
			propagation.TraceContext{},
			propagation.Baggage{},
		),
		serviceName: serviceName,
	}
}

// Extract returns ctx carrying the inbound trace context and the service name.
//
// A missing or malformed traceparent yields an invalid span context, and the
// caller starts a root span. That is the correct reading of "no trace": the
// request starts a new one rather than continuing something unknown.
func (p ServicePropagator) Extract(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	return WithServiceName(p.TextMapPropagator.Extract(ctx, carrier), p.serviceName)
}

// WithServiceName attaches the service name to ctx.
func WithServiceName(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, serviceNameKey{}, name)
}

// ServiceName returns the service name attached to ctx, or "".
func ServiceName(ctx context.Context) string {
	name, _ := ctx.Value(serviceNameKey{}).(string)
	return name
}

// HTTPCarrier adapts http.Header to a TextMapCarrier, so the same propagator
// works on both sides of an HTTP hop.
type HTTPCarrier http.Header

// Get returns the first value for key.
func (h HTTPCarrier) Get(key string) string { return http.Header(h).Get(key) }

// Set replaces key with value.
func (h HTTPCarrier) Set(key, value string) { http.Header(h).Set(key, value) }

// Keys lists the keys present in the carrier.
func (h HTTPCarrier) Keys() []string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	return keys
}
