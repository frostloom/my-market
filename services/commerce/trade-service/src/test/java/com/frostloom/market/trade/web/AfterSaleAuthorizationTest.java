package com.frostloom.market.trade.web;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.frostloom.market.merchant.Decision;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.merchant.ShopMembershipRepository;
import com.frostloom.market.merchant.ShopPermission;
import com.frostloom.market.trade.aftersale.AfterSaleDecision;
import com.frostloom.market.trade.aftersale.AfterSaleRepository;
import com.frostloom.market.trade.aftersale.AfterSaleService;
import com.frostloom.market.trade.aftersale.PaidLinePort;
import java.time.Instant;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.context.annotation.Bean;
import org.springframework.http.MediaType;
import org.springframework.security.oauth2.jwt.Jwt;
import org.springframework.security.oauth2.jwt.JwtDecoder;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.beans.factory.annotation.Autowired;

/**
 * Who may approve an after-sale.
 *
 * <p>The decision names a shop in the body. That shop id is the caller's
 * choice, so it can never be the authority for acting on the shop's orders:
 * the verified subject must be a member of the <em>line's</em> shop, looked up
 * per request, exactly as the merchant product endpoints do.
 *
 * <p>This runs through MockMvc because the hole was in the seam between the
 * controller and the service: the controller built the actor from the body's
 * shop id, and the service only compared that id to the line's. A direct
 * service test cannot see that seam.
 *
 * <p>Each test names the production change that would make it fail.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=true",
    // No issuer: the production decoder stays inactive, so the stub below is
    // the only JwtDecoder and the chain authenticates.
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    // A URL with no reachable server: the adapters are built but never connect
    // at startup, and the controllers exist.
    // A datasource is named so the controllers exist (the wiring is gated on
    // it). Nothing connects to it: the store below is the one the handler
    // uses, and it is primary so the production store does not win.
    "spring.datasource.url=jdbc:mysql://127.0.0.1:1/trade?connectTimeout=50",
    "spring.datasource.username=trade",
    "spring.datasource.password=trade",
    "market.payment.callback-secret=0123456789abcdef0123456789abcdef"
})
@AutoConfigureMockMvc
class AfterSaleAuthorizationTest {

    private static final String BUYER_TOKEN = "buyer-token";
    private static final String STRANGER_TOKEN = "stranger-token";
    private static final String MERCHANT_TOKEN = "merchant-token";
    private static final String OTHER_SHOP_TOKEN = "other-shop-token";
    private static final long LINE_ID = 77L;
    private static final long LINE_SHOP = 9L;

    /**
     * A membership directory where only {@code merchant} operates shop 9.
     *
     * <p>The buyer is a customer with no membership; the stranger is an
     * authenticated user of another shop.
     */
    @TestConfiguration(proxyBeanMethods = false)
    static class Fixtures {
        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                String subject = switch (token) {
                    case BUYER_TOKEN -> "buyer";
                    case STRANGER_TOKEN -> "stranger";
                    case MERCHANT_TOKEN -> "merchant";
                    case OTHER_SHOP_TOKEN -> "other-shop-merchant";
                    default -> null;
                };
                if (subject == null) {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException("stub");
                }
                return Jwt.withTokenValue(token)
                        .header("alg", "RS256")
                        .claim("sub", subject)
                        .claim("iss", "https://issuer.example/realms/my-market")
                        .claim("aud", List.of("my-market-api"))
                        .claim("realm_access", Map.of("roles", List.of("customer")))
                        .issuedAt(Instant.parse("2026-12-06T09:00:00Z"))
                        .expiresAt(Instant.parse("2030-01-01T00:00:00Z"))
                        .build();
            };
        }

        @Bean
        @org.springframework.context.annotation.Primary
        ShopMembershipService memberships() {
            return new ShopMembershipService((subjectId, shopId) -> {
                if ("other-shop-merchant".equals(subjectId) && shopId == 100L) {
                    return Optional.of(new com.frostloom.market.account.ShopMembership(
                            subjectId, shopId, "OWNER"));
                }
                if ("merchant".equals(subjectId) && shopId == LINE_SHOP) {
                    return Optional.of(new com.frostloom.market.account.ShopMembership(
                            subjectId, shopId, "OWNER"));
                }
                return Optional.empty();
            });
        }

        @Bean
        @org.springframework.context.annotation.Primary
        AfterSaleStore testAfterSaleStore() {
            return new AfterSaleStore();
        }

        @Bean
        @org.springframework.context.annotation.Primary
        AfterSaleService afterSales(AfterSaleStore store, ShopMembershipService memberships) {
            return new AfterSaleService(store, store, (id, amount, ref) -> amount,
                    new OrderControllerTest.NoBilling(), memberships);
        }
    }

    @Autowired
    private MockMvc mvc;

    @Autowired
    private AfterSaleStore store;

    /** Each test starts from a request nobody has decided yet. */
    @org.junit.jupiter.api.BeforeEach
    void resetStore() {
        store.status = "REQUESTED";
    }

    /**
     * Fails if the body's shop id is trusted. A buyer who names the line's real
     * shop id must still be refused: they are not a member of it.
     */
    @Test
    void aBuyerCannotApproveByNamingTheLinesShop() throws Exception {
        mvc.perform(post("/api/after-sales/" + store.requestId + "/decision")
                        .header("Authorization", "Bearer " + BUYER_TOKEN)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"decision\":\"APPROVE\",\"expectedVersion\":1,\"shopId\":"
                                + LINE_SHOP + "}"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));

        org.junit.jupiter.api.Assertions.assertEquals("REQUESTED", store.status,
                "a non-member moved the request");
    }

    /**
     * Fails if membership of some other shop is enough. A merchant who owns
     * shop 100 and names the line's shop in the body is still not a member of
     * the line's shop, and the line's shop is the only one that matters.
     */
    @Test
    void aMemberOfAnotherShopCannotDecide() throws Exception {
        mvc.perform(post("/api/after-sales/" + store.requestId + "/decision")
                        .header("Authorization", "Bearer " + OTHER_SHOP_TOKEN)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"decision\":\"APPROVE\",\"expectedVersion\":1,\"shopId\":"
                                + LINE_SHOP + "}"))
                .andExpect(status().isForbidden());

        org.junit.jupiter.api.Assertions.assertEquals("REQUESTED", store.status);
    }

    /**
     * Fails if the verified member is refused. The actor is the member of the
     * line's shop, and the decision is theirs to make.
     */
    @Test
    void theLinesMemberMayApprove() throws Exception {
        mvc.perform(post("/api/after-sales/" + store.requestId + "/decision")
                        .header("Authorization", "Bearer " + MERCHANT_TOKEN)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"decision\":\"APPROVE\",\"expectedVersion\":1,\"shopId\":"
                                + LINE_SHOP + "}"))
                .andExpect(status().isOk());

        org.junit.jupiter.api.Assertions.assertEquals("REFUNDING", store.status);
    }

    /**
     * Fails if the refund is executable by anyone authenticated. A refund moves
     * money; only an operator may execute one, and a buyer's token is not one.
     */
    @Test
    void aBuyerCannotExecuteTheRefund() throws Exception {
        mvc.perform(post("/api/after-sales/" + store.requestId + "/refund")
                        .header("Authorization", "Bearer " + BUYER_TOKEN)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"generation\":1}"))
                .andExpect(status().isForbidden());
    }

    /** Fails if a missing or unknown decision reaches the enum as a 500. */
    @Test
    void aMissingOrUnknownDecisionIsA400() throws Exception {
        mvc.perform(post("/api/after-sales/" + store.requestId + "/decision")
                        .header("Authorization", "Bearer " + MERCHANT_TOKEN)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isBadRequest())
                .andExpect(jsonPath("$.error.code").value("BAD_REQUEST"));

        mvc.perform(post("/api/after-sales/" + store.requestId + "/decision")
                        .header("Authorization", "Bearer " + MERCHANT_TOKEN)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"decision\":\"MAYBE\",\"expectedVersion\":1}"))
                .andExpect(status().isBadRequest())
                .andExpect(jsonPath("$.error.code").value("BAD_REQUEST"));
    }

    /** Fails if a requested after-sale without a reason reaches the database. */
    @Test
    void aRequestWithoutAReasonIsA400() throws Exception {
        mvc.perform(post("/api/orders/lines/" + LINE_ID + "/after-sales")
                        .header("Authorization", "Bearer " + BUYER_TOKEN)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"quantity\":1,\"operationId\":\"op-1\"}"))
                .andExpect(status().isBadRequest())
                .andExpect(jsonPath("$.error.code").value("BAD_REQUEST"));
    }

    /** Fails if a replayed request reports REQUESTED while the stored row moved on. */
    @Test
    void aRequestReturnsThePersistedStatus() throws Exception {
        store.status = "REFUNDING";

        mvc.perform(post("/api/orders/lines/" + LINE_ID + "/after-sales")
                        .header("Authorization", "Bearer " + BUYER_TOKEN)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"quantity\":1,\"reason\":\"坏了\",\"operationId\":\"op-1\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.status").value("REFUNDING"));
    }

    /** The store the decision acts on, recording the status it was moved to. */
    static final class AfterSaleStore implements AfterSaleRepository, PaidLinePort {
        final long requestId = 1L;
        String status = "REQUESTED";

        @Override
        public long reserveAndCreate(long lineId, String subjectId, long shopId, int quantity,
                String reason, String commandKey, int unitOffset, long refundCents) {
            return requestId;
        }

        @Override
        public Optional<Request> find(long id) {
            return Optional.of(new Request(requestId, LINE_ID, "buyer", LINE_SHOP, 1, "坏了", 1990L,
                    status, 1L, 0L, 1L));
        }

        @Override
        public void save(Request request) {
            status = request.status();
        }

        @Override
        public void saveRejecting(Request request) {
            status = request.status();
        }

        @Override
        public int reservedQuantity(long lineId) {
            return 0;
        }

        @Override
        public int refundedQuantity(long lineId) {
            return 0;
        }

        @Override
        public void recordRefunded(long lineId, int quantity) {
        }

        @Override
        public void recordReversed(long requestId, long reversedCents) {
        }

        @Override
        public Optional<Line> findLine(long lineId) {
            return Optional.of(new Line(lineId, "buyer", LINE_SHOP, 1, 1990L, "PAID", "PHYSICAL", 0L));
        }
    }
}
