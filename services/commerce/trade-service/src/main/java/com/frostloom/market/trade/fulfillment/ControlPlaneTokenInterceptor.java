package com.frostloom.market.trade.fulfillment;

import io.grpc.CallOptions;
import io.grpc.Channel;
import io.grpc.ClientCall;
import io.grpc.ClientInterceptor;
import io.grpc.ForwardingClientCall;
import io.grpc.Metadata;
import io.grpc.MethodDescriptor;

/**
 * Presents Billing's control-plane token on every call.
 *
 * <p>Billing gates its whole gRPC surface on exactly one {@code x-control-token}
 * metadata value. A Java client without it is refused with {@code
 * UNAUTHENTICATED}, and because that status could equally mean "the server
 * never saw the call", the executor would record it as an unknown outcome and
 * retry forever. The token is attached here, once, so no call site can forget it.
 */
public final class ControlPlaneTokenInterceptor implements ClientInterceptor {

    /** The metadata key Billing reads; lowercase because gRPC metadata keys are. */
    public static final Metadata.Key<String> TOKEN =
            Metadata.Key.of("x-control-token", Metadata.ASCII_STRING_MARSHALLER);

    private final String token;

    public ControlPlaneTokenInterceptor(String token) {
        if (token == null || token.isBlank()) {
            throw new IllegalArgumentException(
                    "Billing requires a control-plane token; refusing to build a client without one");
        }
        this.token = token;
    }

    /** Attaches the token to a header bag; the interceptor's only effect. */
    public void attach(Metadata headers) {
        headers.discardAll(TOKEN);
        headers.put(TOKEN, token);
    }

    @Override
    public <ReqT, RespT> ClientCall<ReqT, RespT> interceptCall(MethodDescriptor<ReqT, RespT> method,
            CallOptions options, Channel next) {
        return new ForwardingClientCall.SimpleForwardingClientCall<>(next.newCall(method, options)) {
            @Override
            public void start(Listener<RespT> listener, Metadata headers) {
                attach(headers);
                super.start(listener, headers);
            }
        };
    }
}
