package com.frostloom.market.telemetry;

import java.util.Objects;
import java.util.function.Consumer;
import java.util.function.Function;
import java.util.regex.Pattern;

/**
 * One request's trace context: the W3C trace id and parent span id it arrived
 * with, plus the service name and request id that describe it locally.
 *
 * <p>A context with no parent means this request starts a trace. That is a
 * meaningful state, not a missing value: code that needs a trace id should
 * start a root span, not invent an id.
 *
 * <p>The wire format is W3C {@code traceparent}, so a trace started by a Go
 * service continues here and vice versa. Only version 00 is understood: a
 * future version has fields this class would silently drop, and propagating a
 * half-parsed header is worse than starting a new trace.
 */
public final class TraceContext {

    private static final Pattern TRACEPARENT =
            Pattern.compile("^00-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})$");

    /** A trace id of all zeros is invalid per the spec. */
    private static final String ZERO_TRACE = "00000000000000000000000000000000";
    private static final String ZERO_SPAN = "0000000000000000";

    private final String traceId;
    private final String parentSpanId;
    private final boolean sampled;
    private final String serviceName;
    private final String requestId;

    private TraceContext(String traceId, String parentSpanId, boolean sampled,
            String serviceName, String requestId) {
        this.traceId = traceId;
        this.parentSpanId = parentSpanId;
        this.sampled = sampled;
        this.serviceName = serviceName;
        this.requestId = requestId;
    }

    /**
     * Reads the trace context from inbound headers.
     *
     * @param header looks up one header value, case-insensitively, or returns
     *     null. Callers pass {@code headers::get} for whatever their HTTP
     *     framework calls a header map.
     */
    public static TraceContext extract(Function<String, String> header, String serviceName) {
        String value = header.apply("traceparent");
        if (value == null) {
            return new TraceContext(null, null, false, serviceName, null);
        }
        var matcher = TRACEPARENT.matcher(value.trim().toLowerCase());
        if (!matcher.matches()) {
            return new TraceContext(null, null, false, serviceName, null);
        }
        String trace = matcher.group(1);
        String span = matcher.group(2);
        if (ZERO_TRACE.equals(trace) || ZERO_SPAN.equals(span)) {
            return new TraceContext(null, null, false, serviceName, null);
        }
        boolean sampled = (Integer.parseInt(matcher.group(3), 16) & 0x01) == 1;
        return new TraceContext(trace, span, sampled, serviceName, null);
    }

    /** Returns a copy carrying a request id, which is separate from the trace. */
    public TraceContext withRequestId(String id) {
        return new TraceContext(traceId, parentSpanId, sampled, serviceName, id);
    }

    /**
     * Writes this context to outbound headers. A context with no trace writes
     * nothing: an empty traceparent is a malformed header, not an absence.
     */
    public void inject(Consumer<String> setTraceparent) {
        if (traceId != null) {
            setTraceparent.accept("00-" + traceId + "-" + parentSpanId + "-" + (sampled ? "01" : "00"));
        }
    }

    /** Injects into a header map with the standard header name. */
    public void injectInto(java.util.Map<String, String> headers) {
        inject(value -> headers.put("traceparent", value));
    }

    public boolean hasParent() {
        return traceId != null;
    }

    public String traceId() {
        return traceId;
    }

    public String parentSpanId() {
        return parentSpanId;
    }

    public boolean sampled() {
        return sampled;
    }

    public String serviceName() {
        return serviceName;
    }

    public String requestId() {
        return requestId;
    }

    @Override
    public boolean equals(Object other) {
        if (this == other) {
            return true;
        }
        if (!(other instanceof TraceContext that)) {
            return false;
        }
        return sampled == that.sampled
                && Objects.equals(traceId, that.traceId)
                && Objects.equals(parentSpanId, that.parentSpanId)
                && Objects.equals(serviceName, that.serviceName)
                && Objects.equals(requestId, that.requestId);
    }

    @Override
    public int hashCode() {
        return Objects.hash(traceId, parentSpanId, sampled, serviceName, requestId);
    }

    @Override
    public String toString() {
        return "TraceContext[trace=" + traceId + ", service=" + serviceName
                + ", request=" + requestId + "]";
    }
}
