package com.frostloom.market.trade;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.header;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import org.junit.jupiter.api.Nested;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.test.web.servlet.MockMvc;

/**
 * The trade service's request fence.
 *
 * <p>Probes and the scrape endpoint are anonymous; everything else is
 * fail-closed. With no identity provider configured there is no
 * {@code JwtDecoder}, so the chain denies rather than admits an unverifiable
 * caller — and the shopping endpoints are exactly the ones that must not be
 * reachable by nobody.
 *
 * <p>This runs with no datasource, which is also the state a misconfigured
 * deployment lands in: the process answers its probes and refuses business.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=true",
    // A URL with no reachable server: the adapters are built but never connect
    // at startup, and the controllers exist — which is what the fence is for.
    // Without it there are no endpoints to guard, and the test would pass
    // against 404s instead of refusals.
    "spring.datasource.url=jdbc:mysql://127.0.0.1:1/trade?connectTimeout=50",
    "spring.datasource.username=trade",
    "spring.datasource.password=trade"
})
@AutoConfigureMockMvc
class TradeSecurityTest {

    /** The callback secret both nested contexts share. */
    static final String SECRET = "0123456789abcdef0123456789abcdef";

    @Autowired
    private MockMvc mvc;

    @Test
    void livenessIsAnonymous() throws Exception {
        mvc.perform(get("/health/liveness")).andExpect(status().isOk());
    }

    @Test
    void metricsIsAnonymous() throws Exception {
        mvc.perform(get("/metrics")).andExpect(status().isOk());
    }

    /**
     * Fails if a shopping path is reachable without a verified caller. The cart
     * is one buyer's private basket; the chain is what keeps it that way.
     */
    @Test
    void theCartWithoutADecoderIsDenied() throws Exception {
        mvc.perform(get("/api/cart")).andExpect(status().isForbidden());
    }

    /**
     * Fails if a mutating shopping path is reachable without a verified caller.
     */
    @Test
    void aCheckoutWithoutADecoderIsDenied() throws Exception {
        mvc.perform(post("/api/checkout/preview")
                        .contentType("application/json")
                        .content("{}"))
                .andExpect(status().isForbidden());
    }

    /**
     * The provider's callback is the one business path that must not require a
     * user token: a payment provider has no platform account, and the service
     * re-derives every fact from the stored attempt.
     *
     * <p>This runs in its own context, with a decoder present, because the
     * permit is only meaningful when the chain is actually authenticating
     * callers — with no decoder every path is denied and the distinction
     * disappears.
     */
    @Nested
    @SpringBootTest(properties = {
        "management.prometheus.metrics.export.enabled=true",
        // No issuer: the production decoder stays inactive, so the stub below
        // is the only JwtDecoder and the chain takes its authenticating branch.
        "market.oidc.audience=my-market-api",
        "commerce.health.required-config-keys=spring.datasource.url",
        // The callback is a route only when its controller exists; the trade
        // wiring is gated on a datasource, so one is named. Nothing connects to
        // it at startup.
        "spring.datasource.url=jdbc:mysql://127.0.0.1:1/trade?connectTimeout=50",
        "spring.datasource.username=trade",
        "spring.datasource.password=trade",
        // The callback's own fence is the signature; this test is about the
        // security chain, so a secret is named and the request is signed. With
        // no secret the handler would refuse the unsigned body with a 401 of
        // its own, and a 401 would no longer tell the two fences apart.
        "market.payment.callback-secret=" + TradeSecurityTest.SECRET
    })
    @AutoConfigureMockMvc
    class WithADecoder {

        @org.springframework.boot.test.context.TestConfiguration
        static class Decoder {
            @org.springframework.context.annotation.Bean
            org.springframework.security.oauth2.jwt.JwtDecoder jwtDecoder() {
                return token -> {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException("stub");
                };
            }
        }

        @Autowired
        private MockMvc authenticated;

        /**
         * Fails if the callback sits behind the user fence. A provider cannot
         * present a user token, so the request would never reach the service.
         *
         * <p>The assertion is that the request reaches the handler at all: this
         * context names a datasource that is not there, so the handler fails on
         * the connection — which is the proof it was admitted. A 401 or a 403
         * would mean the fence refused it before the controller ran.
         */
        @Test
        void theProviderCallbackIsAnonymous() throws Exception {
            String body = "{\"provider\":\"x\",\"tradeId\":1,\"amountCents\":1,"
                    + "\"status\":\"SUCCESS\"}";
            try {
                authenticated.perform(post("/api/payments/callback")
                                .header("X-Signature", hmacHex(body))
                                .contentType("application/json")
                                .content(body))
                        .andExpect(status().isOk());
                org.junit.jupiter.api.Assertions.fail(
                        "the handler answered without a database; the fixture is not what it says");
            } catch (jakarta.servlet.ServletException reachedTheHandler) {
                // The chain is a DataSource; its failure may surface as the
                // pool's own wrapper or the driver's connect error.
                String cause = rootCause(reachedTheHandler).getClass().getName();
                org.junit.jupiter.api.Assertions.assertTrue(
                        cause.contains("CannotGetJdbcConnection") || cause.contains("ConnectException"),
                        "expected a database failure, got " + cause);
            }
        }

        /**
         * Fails if the callback's signature fence is not wired. A stranger can
         * reach the port, so the only thing standing between them and every
         * pending order is this check; without it the request would reach the
         * handler (and, with a live database, settle the order).
         */
        @Test
        void theProviderCallbackNeedsItsSignature() throws Exception {
            authenticated.perform(post("/api/payments/callback")
                            .contentType("application/json")
                            .content("{\"provider\":\"x\",\"tradeId\":1,\"amountCents\":1,"
                                    + "\"status\":\"SUCCESS\"}"))
                    .andExpect(status().isUnauthorized());
        }

        private static String hmacHex(String body) {
            try {
                javax.crypto.Mac mac = javax.crypto.Mac.getInstance("HmacSHA256");
                mac.init(new javax.crypto.spec.SecretKeySpec(
                        TradeSecurityTest.SECRET.getBytes(java.nio.charset.StandardCharsets.UTF_8),
                        "HmacSHA256"));
                return java.util.HexFormat.of().formatHex(
                        mac.doFinal(body.getBytes(java.nio.charset.StandardCharsets.UTF_8)));
            } catch (java.security.GeneralSecurityException impossible) {
                throw new IllegalStateException(impossible);
            }
        }

        private static Throwable rootCause(Throwable failure) {
            Throwable cause = failure;
            while (cause.getCause() != null) {
                cause = cause.getCause();
            }
            return cause;
        }

        /**
         * Fails if the fence opens more than the callback. The shopping paths
         * must still need a verified caller.
         */
        @Test
        void theCartStillNeedsAToken() throws Exception {
            authenticated.perform(get("/api/cart"))
                    .andExpect(status().isUnauthorized())
                    .andExpect(header().string("Cache-Control", "no-store"))
                    .andExpect(jsonPath("$.error.code").value("UNAUTHORIZED"))
                    .andExpect(jsonPath("$.error.message").value("unauthorized"));
        }

        @Test
        void theCatalogWithoutATokenCarriesTheJavaErrorEnvelope() throws Exception {
            authenticated.perform(get("/api/catalog/products"))
                    .andExpect(status().isUnauthorized())
                    .andExpect(jsonPath("$.error.code").value("UNAUTHORIZED"))
                    .andExpect(jsonPath("$.error.message").value("unauthorized"));
        }
    }
}
