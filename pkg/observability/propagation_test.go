package observability

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// The incoming trace is a fixed, well-formed W3C trace id.
const incomingTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"

// A turn started inside an existing trace continues it. Starting a new root
// unconditionally is how a trace breaks at every service boundary: each hop
// invents its own trace and no query can follow a request across them.
func TestStartTurnContinuesIncomingTrace(t *testing.T) {
	parent := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    mustTraceID(t, incomingTraceID),
		SpanID:     trace.SpanID{0x00, 0xf0, 0x67, 0xaa, 0x0b, 0xa9, 0x02, 0xb7},
		TraceFlags: trace.FlagsSampled,
		Remote:     true,
	})
	ctx := trace.ContextWithSpanContext(context.Background(), parent)

	o := newTestObserver(t)
	_, turn := o.StartTurn(ctx, "jev_selective")
	if turn == nil {
		t.Fatal("no turn")
	}
	defer turn.End(200, Summary{})
	if got := turn.TraceID(); got != incomingTraceID {
		t.Fatalf("turn TraceID = %q, want the incoming %q", got, incomingTraceID)
	}
}

// With no incoming trace, the turn is a new root: a request that starts here
// is the start of a trace, and the sampler must still see it.
func TestStartTurnStartsRootWithoutIncomingTrace(t *testing.T) {
	o := newTestObserver(t)
	_, turn := o.StartTurn(context.Background(), "model")
	defer turn.End(200, Summary{})
	if turn.TraceID() == "" {
		t.Fatal("a turn with no parent has no trace id")
	}
	if turn.TraceID() == incomingTraceID {
		t.Fatal("the turn adopted an unrelated trace id")
	}
}

// The service name is configuration, not a constant. Two services sharing one
// binary must appear under their own names in the trace backend.
func TestServiceNameIsConfigurable(t *testing.T) {
	if got := (Config{ServiceName: "commerce-edge"}).serviceNameOrDefault(); got != "commerce-edge" {
		t.Fatalf("serviceNameOrDefault = %q", got)
	}
	// An unset name keeps the historical default so an un-updated deployment
	// does not silently lose its service attribution.
	if got := (Config{}).serviceNameOrDefault(); got != defaultServiceName {
		t.Fatalf("default service name = %q", got)
	}

	// The environment is what a deployment sets, and it must reach the config.
	cfg, err := ConfigFromEnv(func(key string) string {
		return map[string]string{
			"AGENT_LANGFUSE_ENABLED":             "true",
			"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "https://cloud.langfuse.com/api/public/otel/v1/traces",
			"LANGFUSE_PUBLIC_KEY":                "pk",
			"LANGFUSE_SECRET_KEY":                "sk",
			"AGENT_LANGFUSE_HASH_KEY":            "hhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhh",
			"OTEL_SERVICE_NAME":                  "commerce-edge",
		}[key]
	})
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	if cfg.serviceNameOrDefault() != "commerce-edge" {
		t.Fatalf("service name from env = %q", cfg.serviceNameOrDefault())
	}
}

// Request id and trace id are separate: one names the client request, the
// other names the causal chain. They must not be derived from each other.
func TestRequestIDIsNotTraceID(t *testing.T) {
	o := newTestObserver(t)
	ctx := WithRequestID(context.Background(), "req-1")
	_, turn := o.StartTurn(ctx, "model")
	defer turn.End(200, Summary{})
	if got := RequestID(ctx); got != "req-1" {
		t.Fatalf("RequestID = %q", got)
	}
	if RequestID(ctx) == turn.TraceID() {
		t.Fatal("the request id was reused as the trace id")
	}
}

func newTestObserver(t *testing.T) *Observer {
	t.Helper()
	o, err := New(context.Background(), Config{
		Enabled:       true,
		Endpoint:      "http://127.0.0.1:1/api/public/otel/v1/traces",
		PublicKey:     "pk-test",
		SecretKey:     "sk-private",
		HashKey:       "hhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhh",
		Release:       "test-commit",
		Environment:   "evaluation",
		SampleRate:    1,
		QueueSize:     16,
		ExportTimeout: time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = o.Shutdown(context.Background()) })
	return o
}

func mustTraceID(t *testing.T, hex string) trace.TraceID {
	t.Helper()
	id, err := trace.TraceIDFromHex(hex)
	if err != nil {
		t.Fatalf("trace id %q: %v", hex, err)
	}
	return id
}
