package com.frostloom.market.edge;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.test.web.servlet.MockMvc;

/**
 * The edge's request fence as a whole.
 *
 * <p>Probes and the scrape endpoint are anonymous: a probe that 401s restarts
 * the pod forever. Every other path is fail-closed — with no identity provider
 * configured there is no {@code JwtDecoder}, so the chain denies rather than
 * admits an unverifiable caller. That is the state this test runs in, and it is
 * the state a misconfigured deployment must land in.
 *
 * <p>The converter itself (verified Jwt → PrincipalContext + realm roles) is
 * covered by {@link PrincipalAuthenticationConverterTest}; this test covers the
 * chain that decides whether a converter gets to run at all.
 */
@SpringBootTest(properties = "management.prometheus.metrics.export.enabled=true")
@AutoConfigureMockMvc
class EdgeSecurityTest {

    @Autowired
    private MockMvc mvc;

    @Test
    void livenessIsAnonymous() throws Exception {
        mvc.perform(get("/health/liveness")).andExpect(status().isOk());
    }

    @Test
    void readinessIsAnonymousEvenWhenItReportsDown() throws Exception {
        // 503, not 401: the probe must be able to read the answer.
        mvc.perform(get("/health/readiness")).andExpect(status().isServiceUnavailable());
    }

    @Test
    void metricsIsAnonymous() throws Exception {
        mvc.perform(get("/metrics")).andExpect(status().isOk());
    }

    @Test
    void aBusinessPathWithoutADecoderIsDenied() throws Exception {
        mvc.perform(get("/api/v1/anything")).andExpect(status().isForbidden());
    }
}
