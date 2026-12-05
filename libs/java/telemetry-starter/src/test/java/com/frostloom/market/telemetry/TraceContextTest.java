package com.frostloom.market.telemetry;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.util.HashMap;
import java.util.Map;
import org.junit.jupiter.api.Test;

/**
 * W3C trace-context propagation for Java services.
 *
 * <p>This is the Java counterpart of {@code libs/go/telemetry}. It has to agree
 * on the wire format with the Go services, because a trace that a Go service
 * started must continue in Java and vice versa. It does not export anything:
 * exporting is Langfuse's job, and a second exporter is a second source of
 * truth.
 */
class TraceContextTest {

    private static final String TRACE_ID = "4bf92f3577b34da6a3ce929d0e0e4736";
    private static final String SPAN_ID = "00f067aa0ba902b7";

    @Test
    void extractsAValidTraceparent() {
        Map<String, String> headers = Map.of("traceparent", "00-" + TRACE_ID + "-" + SPAN_ID + "-01");

        TraceContext ctx = TraceContext.extract(headers::get, "commerce-edge");

        assertEquals(TRACE_ID, ctx.traceId());
        assertEquals(SPAN_ID, ctx.parentSpanId());
        assertTrue(ctx.sampled());
        assertEquals("commerce-edge", ctx.serviceName());
    }

    /** No traceparent means this request starts a trace, not continues one. */
    @Test
    void missingTraceparentStartsFresh() {
        TraceContext ctx = TraceContext.extract(key -> null, "commerce-edge");
        assertNull(ctx.traceId());
        assertFalse(ctx.hasParent());
    }

    @Test
    void malformedTraceparentIsIgnored() {
        for (String value : new String[] {
                "garbage",
                "00-" + TRACE_ID,
                "00-nothex-" + SPAN_ID + "-01",
                "00-" + TRACE_ID + "-" + SPAN_ID,
                "00-" + TRACE_ID + "-" + SPAN_ID + "-01-extra",
        }) {
            TraceContext ctx = TraceContext.extract(key -> value, "edge");
            assertNull(ctx.traceId(), "accepted malformed traceparent: " + value);
        }
    }

    /**
     * Version 00 is the only version this implementation understands. A future
     * version with extra fields is parsed leniently by the spec, but a service
     * that guesses at unknown fields propagates garbage; rejecting is the safe
     * reading.
     */
    @Test
    void rejectsUnknownVersion() {
        TraceContext ctx = TraceContext.extract(
                key -> "01-" + TRACE_ID + "-" + SPAN_ID + "-01-extra", "edge");
        assertNull(ctx.traceId());
    }

    /**
     * The spec reserves an all-zero trace or span id as invalid. Accepting one
     * produces a trace that cannot be correlated and a span id that collides
     * with every other invalid one.
     */
    @Test
    void rejectsAllZeroIds() {
        String zeroTrace = "0".repeat(32);
        String zeroSpan = "0".repeat(16);
        for (String value : new String[] {
                "00-" + zeroTrace + "-" + SPAN_ID + "-01",
                "00-" + TRACE_ID + "-" + zeroSpan + "-01",
        }) {
            TraceContext ctx = TraceContext.extract(key -> value, "edge");
            assertNull(ctx.traceId(), "accepted an all-zero id: " + value);
        }
    }

    /** Inject writes the same trace id back out for the next hop. */
    @Test
    void injectRoundTrips() {
        Map<String, String> inbound = Map.of("traceparent", "00-" + TRACE_ID + "-" + SPAN_ID + "-01");
        TraceContext ctx = TraceContext.extract(inbound::get, "edge");

        Map<String, String> outbound = new HashMap<>();
        ctx.injectInto(outbound);

        String traceparent = outbound.get("traceparent");
        assertTrue(traceparent != null && traceparent.contains(TRACE_ID));
        assertEquals("00-" + TRACE_ID + "-" + SPAN_ID + "-01", traceparent);
    }

    /** A fresh context has nothing to inject: no trace means no header. */
    @Test
    void freshContextInjectsNothing() {
        Map<String, String> outbound = new HashMap<>();
        TraceContext.extract(key -> null, "edge").injectInto(outbound);
        assertTrue(outbound.isEmpty());
    }

    /**
     * The request id is not the trace id. A retry keeps its request id and gets
     * a new trace; conflating them makes retries invisible in one direction and
     * fake continuations in the other.
     */
    @Test
    void requestIdIsSeparateFromTraceId() {
        TraceContext ctx = TraceContext.extract(
                key -> "00-" + TRACE_ID + "-" + SPAN_ID + "-01", "edge");
        ctx = ctx.withRequestId("req-1");
        assertEquals("req-1", ctx.requestId());
        assertEquals(TRACE_ID, ctx.traceId());
        assertFalse("req-1".equals(ctx.traceId()));
    }
}
