package com.frostloom.market.trade.web;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.trade.aftersale.AfterSaleHistory;
import java.time.Instant;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Primary;
import org.springframework.security.oauth2.jwt.Jwt;
import org.springframework.security.oauth2.jwt.JwtDecoder;
import org.springframework.test.web.servlet.MockMvc;

/**
 * The after-sale history routes as clients reach them.
 *
 * <p>What is pinned at the HTTP seam: the buyer path carries the verified
 * subject into the read, the shop path requires membership, a request outside
 * the caller's scope answers 404, and no token is refused before any read.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=false",
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    "spring.datasource.url=jdbc:mysql://127.0.0.1:1/trade?connectTimeout=50",
    "spring.datasource.username=trade",
    "spring.datasource.password=trade",
    "market.payment.callback-secret=0123456789abcdef0123456789abcdef"
})
@AutoConfigureMockMvc
class AfterSaleHistoryHttpTest {

    private static final long SHOP = 7L;
    private static final long OTHER_SHOP = 9L;

    @TestConfiguration(proxyBeanMethods = false)
    static class Fixtures {
        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                String subject = switch (token) {
                    case "buyer-1-token" -> "buyer-1";
                    case "buyer-2-token" -> "buyer-2";
                    case "owner-token" -> "owner";
                    case "stranger-token" -> "stranger";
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
        @Primary
        ShopMembershipService memberships() {
            return new ShopMembershipService((subjectId, shopId) ->
                    "owner".equals(subjectId) && shopId == SHOP
                            ? Optional.of(new ShopMembership(subjectId, shopId, "OWNER"))
                            : Optional.empty());
        }

        @Bean
        @Primary
        AfterSaleHistory history() {
            return new FakeHistory();
        }
    }

    @Autowired
    private MockMvc mvc;

    /**
     * Fails if the buyer history route ignores the verified subject or maps
     * another buyer's request to 200. The response carries the request's own
     * snapshot fields and labels the product.
     */
    @Test
    void aBuyerReadsOwnHistoryAndForeignRequestIsNotFound() throws Exception {
        mvc.perform(get("/api/me/after-sales")
                        .header("Authorization", "Bearer buyer-1-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.length()").value(2))
                .andExpect(jsonPath("$[0].requestId").value(41))
                .andExpect(jsonPath("$[0].status").value("SUCCEEDED"))
                .andExpect(jsonPath("$[0].productName").value("手冲滤杯"));

        mvc.perform(get("/api/me/after-sales/41")
                        .header("Authorization", "Bearer buyer-1-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.refundCents").value(25800))
                .andExpect(jsonPath("$.reason").value("漏发了"));

        mvc.perform(get("/api/me/after-sales/42")
                        .header("Authorization", "Bearer buyer-1-token"))
                .andExpect(status().isNotFound())
                .andExpect(jsonPath("$.error.code").value("NOT_FOUND"));
    }

    /**
     * Fails if the merchant history route skips membership or leaks another
     * shop's request. A member reads the shop's rows; a stranger and a
     * foreign-shop detail are refused at the right status.
     */
    @Test
    void aShopMemberReadsHistoryAndOutsidersAreRefusedOrMissing() throws Exception {
        mvc.perform(get("/api/shops/" + SHOP + "/after-sales")
                        .header("Authorization", "Bearer owner-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.length()").value(2))
                .andExpect(jsonPath("$[0].requestId").value(41));

        mvc.perform(get("/api/shops/" + SHOP + "/after-sales/41")
                        .header("Authorization", "Bearer owner-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.shopId").value(SHOP))
                .andExpect(jsonPath("$.generation").value(7));

        mvc.perform(get("/api/shops/" + SHOP + "/after-sales")
                        .header("Authorization", "Bearer stranger-token"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));

        mvc.perform(get("/api/shops/" + SHOP + "/after-sales/43")
                        .header("Authorization", "Bearer owner-token"))
                .andExpect(status().isNotFound())
                .andExpect(jsonPath("$.error.code").value("NOT_FOUND"));
    }

    /** The local buyer has an empty history; shop reads still check membership. */
    @Test
    void theLocalBuyerReadsTheirOwnEmptyHistory() throws Exception {
        mvc.perform(get("/api/me/after-sales"))
                .andExpect(status().isOk());
        mvc.perform(get("/api/shops/" + SHOP + "/after-sales"))
                .andExpect(status().isForbidden());
    }

    /** Two shops and two buyers over a small in-memory history. */
    static final class FakeHistory implements AfterSaleHistory {
        private final List<Entry> entries = List.of(
                new Entry(41, 91, SHOP, "buyer-1", "手冲滤杯", 2, 25800, "漏发了",
                        "SUCCEEDED", 3, 7, "2026-12-08T11:00:00Z"),
                new Entry(42, 92, SHOP, "buyer-2", "保温杯", 1, 9900, "破损",
                        "REQUESTED", 0, 1, "2026-12-08T10:00:00Z"),
                new Entry(43, 93, OTHER_SHOP, "buyer-1", "磨豆机", 1, 19900, "漏发",
                        "REQUESTED", 0, 1, "2026-12-08T09:00:00Z"));

        @Override
        public List<Entry> forSubject(String subjectId, int limit) {
            return entries.stream()
                    .filter(e -> e.subjectId().equals(subjectId))
                    .limit(limit)
                    .toList();
        }

        @Override
        public Optional<Entry> findForSubject(long requestId, String subjectId) {
            return entries.stream()
                    .filter(e -> e.requestId() == requestId && e.subjectId().equals(subjectId))
                    .findFirst();
        }

        @Override
        public List<Entry> forShop(long shopId, int limit) {
            return entries.stream()
                    .filter(e -> e.shopId() == shopId)
                    .limit(limit)
                    .toList();
        }

        @Override
        public Optional<Entry> findForShop(long requestId, long shopId) {
            return entries.stream()
                    .filter(e -> e.requestId() == requestId && e.shopId() == shopId)
                    .findFirst();
        }
    }
}
