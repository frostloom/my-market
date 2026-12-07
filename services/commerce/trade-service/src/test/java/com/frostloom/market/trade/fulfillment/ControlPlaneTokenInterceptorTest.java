package com.frostloom.market.trade.fulfillment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import io.grpc.CallOptions;
import io.grpc.ManagedChannel;
import io.grpc.Metadata;
import io.grpc.MethodDescriptor;
import java.util.List;
import org.junit.jupiter.api.Test;

/** Billing's control plane is token-gated; the client must present it on every call. */
class ControlPlaneTokenInterceptorTest {

    /** gRPC has no built-in identity marshaller; the test only needs a wire type. */
    private static final MethodDescriptor.Marshaller<Object> STRING_MARSHALLER =
            new MethodDescriptor.Marshaller<>() {
                @Override
                public java.io.InputStream stream(Object value) {
                    return new java.io.ByteArrayInputStream(new byte[0]);
                }

                @Override
                public Object parse(java.io.InputStream stream) {
                    return "";
                }
            };

    @Test
    void everyCallCarriesExactlyOneControlPlaneToken() {
        Metadata headers = new Metadata();
        ControlPlaneTokenInterceptor interceptor = new ControlPlaneTokenInterceptor("control-token");

        interceptor.attach(headers);

        assertEquals(List.of("control-token"), values(headers),
                "a call must present the control token exactly once");
    }

    /** Metadata hands back an Iterable; compare a materialized copy. */
    private static List<String> values(Metadata headers) {
        List<String> collected = new java.util.ArrayList<>();
        headers.getAll(ControlPlaneTokenInterceptor.TOKEN).forEach(collected::add);
        return collected;
    }

    @Test
    void anEmptyTokenRefusesToBuildTheInterceptor() {
        assertThrows(IllegalArgumentException.class, () -> new ControlPlaneTokenInterceptor("  "));
    }

    @Test
    void anInterceptedCallActuallyCarriesTheToken() {
        Metadata seen = new Metadata();
        ControlPlaneTokenInterceptor interceptor = new ControlPlaneTokenInterceptor("control-token");

        // The interceptor is the only thing between the stub and the channel, so
        // this exercises the path a real call takes rather than the helper alone.
        io.grpc.Channel channel = new io.grpc.Channel() {
            @Override
            public <ReqT, RespT> io.grpc.ClientCall<ReqT, RespT> newCall(
                    MethodDescriptor<ReqT, RespT> method, CallOptions callOptions) {
                return new io.grpc.ClientCall<ReqT, RespT>() {
                    @Override
                    public void start(Listener<RespT> listener, Metadata headers) {
                        seen.merge(headers);
                    }

                    @Override
                    public void request(int numMessages) {
                    }

                    @Override
                    public void cancel(String message, Throwable cause) {
                    }

                    @Override
                    public void halfClose() {
                    }

                    @Override
                    public void sendMessage(ReqT message) {
                    }
                };
            }

            @Override
            public String authority() {
                return "test";
            }
        };
        io.grpc.ClientCall<Object, Object> call = interceptor.interceptCall(
                MethodDescriptor.newBuilder()
                        .setType(MethodDescriptor.MethodType.UNARY)
                        .setFullMethodName("billing.v1.BillingService/Credit")
                        .setRequestMarshaller(STRING_MARSHALLER)
                        .setResponseMarshaller(STRING_MARSHALLER)
                        .build(),
                CallOptions.DEFAULT, channel);
        call.start(new io.grpc.ClientCall.Listener<Object>() {
        }, new Metadata());

        assertEquals(List.of("control-token"), values(seen));
    }
}
