package observability

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type Observer struct {
	durable         *durableSpoolClient
	durableExporter *otlptrace.Exporter
	cfg             Config
	provider        *sdktrace.TracerProvider
	tracer          trace.Tracer
	processor       *boundedProcessor
	registry        *prometheus.Registry
}
type Turn struct {
	observer  *Observer
	root      trace.Span
	mu        sync.RWMutex
	common    []attribute.KeyValue
	toolTrace []toolNote
}
type toolNote struct {
	Name   string `json:"name"`
	Result string `json:"result"`
}
type turnKey struct{}
type Operation struct {
	span     trace.Span
	observer *Observer
}
type Usage struct {
	Protocol                                           string
	Input, Output, CacheRead, CacheMiss, CacheCreation *int64
}
type Summary struct {
	Pending                                                         bool
	Stage                                                           string
	LLMCalls, JevCalls, JevErrors, LLMUsageMissing, JevUsageMissing int
	FastPath                                                        bool
	FastReason, Intent                                              string
	IntentConfidence                                                float64
	JevEnabled, JevBlocked, JevShortCircuit                         bool
	RouteShape, FastPathTool                                        string
	ShapeConfidence, LegitProbability, RiskScore, RiskConfidence    float64
	FastPathEligible                                                bool
}

func New(ctx context.Context, c Config) (*Observer, error) {
	if !c.Enabled {
		return nil, nil
	}
	if c.DurableSpool != nil {
		copied := *c.DurableSpool
		c.DurableSpool = &copied
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	if c.QueueSize == 0 {
		c.QueueSize = 256
	}
	if c.ExportTimeout == 0 {
		c.ExportTimeout = 2 * time.Second
	}
	var exp *otlptrace.Exporter
	var err error
	var durable *durableSpoolClient
	if c.DurableSpool != nil {
		durable = newDurableSpoolClient(*c.DurableSpool)
		exp, err = otlptrace.New(ctx, durable)
	} else {
		auth := base64.StdEncoding.EncodeToString([]byte(c.PublicKey + ":" + c.SecretKey))
		exp, err = otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(c.Endpoint), otlptracehttp.WithHeaders(map[string]string{"Authorization": "Basic " + auth, "x-langfuse-ingestion-version": "4"}), otlptracehttp.WithTimeout(c.ExportTimeout), otlptracehttp.WithHTTPClient(&http.Client{Transport: &exportDiagnosticTransport{}, Timeout: c.ExportTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}), otlptracehttp.WithMaxRequestSize(1<<20), otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}))
	}
	if err != nil {
		return nil, err
	}
	processor := newProcessorWithDurable(exp, c.QueueSize, c.ExportTimeout, durable)
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(processor), sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(c.SampleRate))), sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", c.serviceNameOrDefault()))), sdktrace.WithRawSpanLimits(sdktrace.SpanLimits{AttributeCountLimit: 48, AttributeValueLengthLimit: 4096, EventCountLimit: sdktrace.DefaultEventCountLimit, LinkCountLimit: sdktrace.DefaultLinkCountLimit, AttributePerEventCountLimit: sdktrace.DefaultAttributePerEventCountLimit, AttributePerLinkCountLimit: sdktrace.DefaultAttributePerLinkCountLimit}))
	o := &Observer{durable: durable, durableExporter: exp, cfg: c, provider: provider, tracer: provider.Tracer("ai-gateway/langfuse"), processor: processor, registry: prometheus.NewRegistry()}
	for name, read := range map[string]func() float64{"accepted": func() float64 { return float64(processor.counts.accepted.Load()) }, "dropped": func() float64 { return float64(processor.counts.dropped.Load()) }, "exported": func() float64 { return float64(processor.counts.exported.Load()) }, "failed": func() float64 { return float64(processor.counts.failed.Load()) }, "batches": func() float64 { return float64(processor.counts.batches.Load()) }, "turns": func() float64 { return float64(processor.counts.turns.Load()) }, "sampled_turns": func() float64 { return float64(processor.counts.sampledTurns.Load()) }} {
		o.registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "agent_langfuse_" + name + "_total", Help: "Local telemetry counter: " + name}, read))
	}
	if durable != nil {
		o.registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "agent_langfuse_persisted_total", Help: "Locally persisted telemetry spans"}, func() float64 { return float64(processor.counts.persisted.Load()) }))
	}
	o.registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "agent_langfuse_queue_depth", Help: "Spans awaiting export"}, func() float64 { return float64(len(processor.queue)) }))
	return o, nil
}
func (o *Observer) Gatherer() prometheus.Gatherer {
	if o == nil {
		return nil
	}
	return o.registry
}
func (o *Observer) Stats() Stats {
	if o == nil {
		return Stats{}
	}
	return o.processor.stats()
}
func (o *Observer) Shutdown(ctx context.Context) error {
	if o == nil {
		return nil
	}
	if o.durable != nil {
		// The SDK turns subsequent Shutdown calls into no-ops and can skip
		// processors entirely for a pre-canceled context. Preserve the owned
		// durable worker's sticky failure and ensure it always receives stop.
		if ctx.Err() != nil {
			o.processor.cancel()
		}
		err := o.processor.Shutdown(ctx)
		return errors.Join(err, o.provider.Shutdown(ctx))
	}
	return o.provider.Shutdown(ctx)
}

type ExperimentLink struct {
	ID, Name, DatasetID, ItemID, ExpectedOutput string
	Input, Output                               any
	Metadata                                    map[string]string
}

// RecordExperiment writes one root span the dataset grader can match.
// The root observation id is this span's own id, which is what makes
// isExperimentItemRootSpan true after Langfuse stores the event.
func (o *Observer) RecordExperiment(ctx context.Context, link ExperimentLink) error {
	if o == nil || !o.cfg.Enabled {
		return errors.New("langfuse export disabled")
	}
	if link.DatasetID == "" || link.ItemID == "" || link.ID == "" {
		return errors.New("experiment link is incomplete")
	}
	_, span := o.tracer.Start(ctx, "agent.turn", trace.WithNewRoot(), trace.WithAttributes(
		attribute.String("langfuse.version", "agent-observability.v1"),
		attribute.String("langfuse.release", o.cfg.Release),
		attribute.String("langfuse.environment", o.cfg.Environment),
		attribute.StringSlice("langfuse.trace.tags", []string{o.cfg.Environment, "dataset-experiment"}),
		attribute.String("langfuse.observation.type", "agent"),
		attribute.String("langfuse.experiment.id", link.ID),
		attribute.String("langfuse.experiment.name", link.Name),
		attribute.String("langfuse.experiment.dataset.id", link.DatasetID),
		attribute.String("langfuse.experiment.item.id", link.ItemID),
	))
	span.SetAttributes(attribute.String("langfuse.experiment.item.root_observation_id", span.SpanContext().SpanID().String()))
	if link.ExpectedOutput != "" {
		span.SetAttributes(attribute.String("langfuse.experiment.item.expected_output", clip(redact(link.ExpectedOutput), contentLimit)))
	}
	o.content(span, "input", link.Input)
	o.content(span, "output", link.Output)
	for key, value := range link.Metadata {
		span.SetAttributes(meta(key, clip(redact(value), 3500)))
	}
	span.End()
	return nil
}

func (o *Observer) ForceFlush(ctx context.Context) error {
	if o == nil {
		return nil
	}
	if o.durable != nil {
		return o.processor.ForceFlush(ctx)
	}
	return o.provider.ForceFlush(ctx)
}
func (o *Observer) alias(domain, value string) string {
	h := hmac.New(sha256.New, []byte(o.cfg.HashKey))
	h.Write([]byte(domain + "\x00" + value))
	return hex.EncodeToString(h.Sum(nil))
}
func meta(key, value string) attribute.KeyValue {
	return attribute.String("langfuse.observation.metadata."+key, value)
}
func (o *Observer) StartTurn(ctx context.Context, routing string) (context.Context, *Turn) {
	if o == nil {
		return ctx, nil
	}
	common := []attribute.KeyValue{attribute.String("langfuse.version", "agent-observability.v1"), attribute.String("langfuse.release", o.cfg.Release), attribute.String("langfuse.environment", o.cfg.Environment), attribute.StringSlice("langfuse.trace.tags", []string{o.cfg.Environment}), meta("routing_mode", routing)}
	// Only a turn with no inbound trace is a new root. A turn that arrives
	// inside an existing trace must continue it, or the trace breaks at every
	// service boundary.
	opts := []trace.SpanStartOption{}
	if !trace.SpanContextFromContext(ctx).IsValid() {
		opts = append(opts, trace.WithNewRoot())
	}
	if evaluation, ok := ctx.Value(evaluationKey{}).(*EvaluationRun); ok {
		common = append(common, evaluation.common...)
		common = append(common, meta("turn_index", strconv.FormatInt(evaluation.turns.Add(1), 10)))
		opts = nil
	}
	opts = append(opts, trace.WithAttributes(append(common, attribute.String("langfuse.observation.type", "agent"))...))
	ctx, span := o.tracer.Start(ctx, "agent.turn", opts...)
	turn := &Turn{observer: o, root: span, common: common}
	o.processor.counts.turns.Add(1)
	if span.IsRecording() {
		o.processor.counts.sampledTurns.Add(1)
	}
	return context.WithValue(ctx, turnKey{}, turn), turn
}
func NoteTool(ctx context.Context, name, result string) {
	t, _ := ctx.Value(turnKey{}).(*Turn)
	if t == nil || name == "" {
		return
	}
	if len(result) > 500 {
		result = result[:500]
	}
	t.mu.Lock()
	if len(t.toolTrace) < 8 {
		t.toolTrace = append(t.toolTrace, toolNote{Name: name, Result: result})
	}
	t.mu.Unlock()
}
func (t *Turn) BindIdentity(tenant uint64, sid string) {
	if t == nil {
		return
	}
	attrs := []attribute.KeyValue{attribute.String("langfuse.user.id", t.observer.alias("tenant", strconv.FormatUint(tenant, 10))), attribute.String("langfuse.session.id", t.observer.alias("session", strconv.FormatUint(tenant, 10)+":"+sid))}
	t.mu.Lock()
	t.common = append(t.common, attrs...)
	t.mu.Unlock()
	t.root.SetAttributes(attrs...)
}
func Start(ctx context.Context, name, kind string) (context.Context, *Operation) {
	t, _ := ctx.Value(turnKey{}).(*Turn)
	if t == nil {
		return ctx, nil
	}
	t.mu.RLock()
	common := append([]attribute.KeyValue(nil), t.common...)
	t.mu.RUnlock()
	ctx, span := t.observer.tracer.Start(ctx, name, trace.WithAttributes(append(common, attribute.String("langfuse.observation.type", kind))...))
	return ctx, &Operation{span: span, observer: t.observer}
}
func (o *Operation) Model(name string) {
	if o != nil {
		o.span.SetAttributes(attribute.String("langfuse.observation.model.name", name))
	}
}

// BasePrompt links evaluation generations to the immutable base template only.
// Dynamic hints and conversation history remain part of the application input.
func (o *Operation) BasePrompt(hash string) {
	if o == nil || o.observer == nil || o.observer.cfg.Environment != "evaluation" {
		return
	}
	decoded, err := hex.DecodeString(hash)
	if err != nil || len(decoded) != sha256.Size || hex.EncodeToString(decoded) != hash {
		return
	}
	o.span.SetAttributes(
		attribute.String("langfuse.observation.prompt.name", "customer-service/system/"+hash),
		attribute.Int("langfuse.observation.prompt.version", 1),
		meta("prompt_scope", "base_system_only"),
		meta("base_prompt_sha256", hash),
	)
}
func (o *Operation) Usage(u Usage) {
	if o == nil {
		return
	}
	details := map[string]int64{}
	set := func(key string, value *int64) {
		if value != nil && *value >= 0 {
			details[key] = *value
		}
	}
	set("input", u.Input)
	set("output", u.Output)
	complete := u.Input != nil && u.Output != nil && *u.Input >= 0 && *u.Output >= 0
	if u.Protocol == "openai" && u.CacheRead != nil && *u.CacheRead >= 0 {
		if u.Input != nil && *u.CacheRead <= *u.Input {
			details["input"] = *u.Input - *u.CacheRead
			details["cache_read_input_tokens"] = *u.CacheRead
		} else {
			complete = false
		}
	} else {
		set("cache_read_input_tokens", u.CacheRead)
	}
	set("cache_creation_input_tokens", u.CacheCreation)
	o.span.SetAttributes(meta("usage_complete", strconv.FormatBool(complete)), meta("usage_protocol", u.Protocol))
	if u.CacheMiss != nil {
		o.span.SetAttributes(meta("provider_cache_miss_tokens", strconv.FormatInt(*u.CacheMiss, 10)))
	}
	if len(details) > 0 {
		raw, _ := json.Marshal(details)
		o.span.SetAttributes(attribute.String("langfuse.observation.usage_details", string(raw)))
	}
}
func (o *Operation) End(err error) {
	if o == nil {
		return
	}
	if err != nil {
		o.span.SetStatus(codes.Error, "operation failed")
		if o.observer != nil && o.observer.cfg.CaptureContent {
			o.span.SetAttributes(meta("error_summary", redact(err.Error())))
		}
		o.span.SetAttributes(attribute.String("langfuse.observation.level", "ERROR"))
	}
	o.span.End()
}
func (t *Turn) End(status int, s Summary) {
	if t == nil {
		return
	}
	t.root.SetAttributes(meta("http_status", strconv.Itoa(status)), meta("stage", s.Stage), meta("pending_confirm", strconv.FormatBool(s.Pending)), meta("llm_calls", strconv.Itoa(s.LLMCalls)), meta("jev_calls", strconv.Itoa(s.JevCalls)), meta("jev_errors", strconv.Itoa(s.JevErrors)), meta("llm_usage_missing", strconv.Itoa(s.LLMUsageMissing)), meta("jev_usage_missing", strconv.Itoa(s.JevUsageMissing)), meta("jev_fast_path", strconv.FormatBool(s.FastPath)), meta("jev_fast_path_reason", s.FastReason), meta("jev_intent", s.Intent), meta("jev_intent_confidence", strconv.FormatFloat(s.IntentConfidence, 'f', -1, 64)))
	t.mu.RLock()
	tools := append([]toolNote(nil), t.toolTrace...)
	t.mu.RUnlock()
	if len(tools) > 0 {
		if raw, err := json.Marshal(tools); err == nil {
			t.root.SetAttributes(meta("tool_trace", string(raw)))
		}
	}
	if s.JevCalls > 0 {
		shape := s.RouteShape
		if shape != "" && shape != "single_read" && shape != "complex" {
			shape = "invalid"
		}
		t.root.SetAttributes(meta("jev_enabled", strconv.FormatBool(s.JevEnabled)), meta("jev_blocked", strconv.FormatBool(s.JevBlocked)), meta("jev_short_circuit", strconv.FormatBool(s.JevShortCircuit)), meta("jev_route_shape", shape), meta("jev_shape_confidence", routingScalar(s.ShapeConfidence, 1)), meta("jev_legit_probability", routingScalar(s.LegitProbability, 1)), meta("jev_risk_score", routingScalar(s.RiskScore, 2)), meta("jev_risk_confidence", routingScalar(s.RiskConfidence, 1)), meta("jev_fast_path_eligible", strconv.FormatBool(s.FastPathEligible)), meta("jev_fast_path_tool", routingToolID(s.FastPathTool)))
	}
	if status >= 400 {
		t.root.SetStatus(codes.Error, "request failed")
	}
	t.root.End()
}

// These bounds sanitize observation metadata only; they never affect routing.
func routingScalar(value, maximum float64) string {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > maximum {
		return "invalid"
	}
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func routingToolID(value string) string {
	if len(value) > 64 {
		return "invalid"
	}
	for i := 0; i < len(value); i++ {
		if value[i] >= 'a' && value[i] <= 'z' || i > 0 && (value[i] >= '0' && value[i] <= '9' || value[i] == '_') {
			continue
		}
		return "invalid"
	}
	return value
}

func (o *Operation) Phase(phase string) {
	if o != nil {
		o.span.SetAttributes(meta("phase", phase))
	}
}
