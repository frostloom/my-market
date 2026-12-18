package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.merchant.ShopMembershipRepository;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.order.ShopOverviewReader;
import java.time.Instant;
import java.util.List;
import java.util.Optional;
import org.junit.jupiter.api.Test;

class ShopOverviewControllerTest {

    private final ShopOverviewReader reader = shopId -> new ShopOverviewReader.Overview(
            shopId, 4, 123400, 2, 1, 3);
    private final ShopMembershipService memberships = new ShopMembershipService(
            new ShopMembershipRepository() {
                @Override
                public Optional<ShopMembership> find(String subjectId, long shopId) {
                    return subjectId.equals("owner-1") && shopId == 7L
                            ? Optional.of(new ShopMembership(subjectId, shopId, "STAFF"))
                            : Optional.empty();
                }
            });
    private final ShopOverviewController controller = new ShopOverviewController(reader, memberships);

    private static PrincipalContext principal(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("merchant-user"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    @Test
    void memberReadsTheirShopSummary() {
        var overview = controller.get(principal("owner-1"), 7L).getBody();
        assertEquals(4, overview.paidOrderCount());
        assertEquals(123400, overview.paidSalesCents());
        assertEquals(2, overview.pendingShipmentCount());
        assertEquals(1, overview.pendingAfterSaleDecisionCount());
        assertEquals(3, overview.refundingAfterSaleCount());
    }

    @Test
    void outsiderCannotReadAnotherShopsSummary() {
        assertThrows(ForbiddenException.class, () -> controller.get(principal("outsider"), 7L));
    }
}
