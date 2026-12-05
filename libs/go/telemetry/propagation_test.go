package telemetry

import (
	"context"
	"net/http"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// incomingTraceID is a fixed, well-formed W3C trace id.
const incomingTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"

// TestPropagation is the task's bound RED/GREEN: an incoming traceparent is
// preserved, and the service name is the caller's, not a hard-coded constant.
func TestPropagation(t *testing.T) {
	carrier := propagation.MapCarrier{
		"traceparent": "00-" + incomingTraceID + "-00f067aa0ba902b7-01",
	}
	ctx := Propagator("commerce-edge").Extract(context.Background(), carrier)
	span := trace.SpanFromContext(ctx)
	if got := span.SpanContext().TraceID().String(); got != incomingTraceID {
		t.Fatalf("TraceID = %q, want %q", got, incomingTraceID)
	}

	if name := ServiceName(ctx); name != "commerce-edge" {
		t.Fatalf("serviceName = %q, want commerce-edge", name)
	}
}

// A request with no traceparent starts a new trace rather than inventing one
// from nothing: the span context must be invalid, and the caller is expected
// to start a root span.
func TestPropagationWithoutTraceparentStartsFresh(t *testing.T) {
	ctx := Propagator("commerce-edge").Extract(context.Background(), propagation.MapCarrier{})
	if span := trace.SpanFromContext(ctx); span.SpanContext().IsValid() {
		t.Fatal("a request with no traceparent produced a span context")
	}
}

// A malformed traceparent is ignored, not turned into a half-valid context.
func TestPropagationRejectsMalformedTraceparent(t *testing.T) {
	for _, value := range []string{
		"garbage",
		"00-" + incomingTraceID,
		"00-nothex-00f067aa0ba902b7-01",
	} {
		carrier := propagation.MapCarrier{"traceparent": value}
		ctx := Propagator("commerce-edge").Extract(context.Background(), carrier)
		if span := trace.SpanFromContext(ctx); span.SpanContext().IsValid() {
			t.Errorf("traceparent %q produced a span context", value)
		}
	}
}

// Inject writes the context's trace id back out, so an outbound call carries
// the same trace as the inbound one.
func TestInjectRoundTrips(t *testing.T) {
	carrier := propagation.MapCarrier{
		"traceparent": "00-" + incomingTraceID + "-00f067aa0ba902b7-01",
	}
	ctx := Propagator("commerce-edge").Extract(context.Background(), carrier)
	span := trace.SpanFromContext(ctx)
	child := trace.ContextWithSpanContext(context.Background(), span.SpanContext())

	out := propagation.MapCarrier{}
	Propagator("commerce-edge").Inject(child, out)
	if got := out.Get("traceparent"); got == "" {
		t.Fatal("Inject wrote no traceparent")
	}
	round := trace.SpanContextFromContext(
		Propagator("commerce-edge").Extract(context.Background(), out))
	if round.TraceID().String() != incomingTraceID {
		t.Fatalf("round trip TraceID = %q", round.TraceID().String())
	}
}

// ServiceName survives a round trip through a context, so middleware can read
// it without threading a second parameter through every call.
func TestServiceNameRoundTrip(t *testing.T) {
	if ServiceName(context.Background()) != "" {
		t.Fatal("a bare context reported a service name")
	}
	ctx := WithServiceName(context.Background(), "mall-bff")
	if got := ServiceName(ctx); got != "mall-bff" {
		t.Fatalf("ServiceName = %q", got)
	}
}

// HTTPCarrier adapts http.Header so the same propagator works on both sides of
// an HTTP hop without a second implementation.
func TestHTTPCarrier(t *testing.T) {
	h := http.Header{}
	h.Set("traceparent", "00-"+incomingTraceID+"-00f067aa0ba902b7-01")
	ctx := Propagator("edge").Extract(context.Background(), HTTPCarrier(h))
	if got := trace.SpanFromContext(ctx).SpanContext().TraceID().String(); got != incomingTraceID {
		t.Fatalf("TraceID = %q", got)
	}

	out := http.Header{}
	Propagator("edge").Inject(trace.ContextWithSpanContext(context.Background(),
		trace.SpanFromContext(ctx).SpanContext()), HTTPCarrier(out))
	if out.Get("traceparent") == "" {
		t.Fatal("no traceparent written to http.Header")
	}
}

// The global propagator is not mutated: a library that installs itself as the
// process-wide default changes behaviour for code that never asked for it.
func TestPropagatorDoesNotInstallGlobal(t *testing.T) {
	before := otel.GetTextMapPropagator()
	_ = Propagator("commerce-edge")
	if after := otel.GetTextMapPropagator(); after != before {
		t.Fatal("Propagator changed the global text map propagator")
	}
}
