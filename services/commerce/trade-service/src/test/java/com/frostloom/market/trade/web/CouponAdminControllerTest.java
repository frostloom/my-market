package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.marketing.CouponAdminRepository;
import com.frostloom.market.security.PrincipalContext;
import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import org.junit.jupiter.api.Test;

class CouponAdminControllerTest {

    private final InMemoryCoupons coupons = new InMemoryCoupons();
    private final CouponAdminController controller = new CouponAdminController(coupons);

    private static PrincipalContext principal(String subject, String... roles) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of(roles), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    @Test
    void onlyPlatformOperatorsManageCoupons() {
        assertThrows(ForbiddenException.class,
                () -> controller.templates(principal("buyer-1", "customer")));
        assertThrows(ForbiddenException.class, () -> controller.createTemplate(
                principal("merchant-1", "merchant-user"),
                new CouponAdminController.CreateTemplateRequest("满减", 1000L, 1, 10,
                        "2026-01-01T00:00:00Z", "2027-01-01T00:00:00Z", false)));
        assertTrue(coupons.templates.isEmpty());
    }

    @Test
    void operatorCreatesTemplateAndStopsIt() {
        var created = controller.createTemplate(principal("ops-1", "platform-operator"),
                new CouponAdminController.CreateTemplateRequest("满 100 减 20", 2000L, 2, 50,
                        "2026-01-01T00:00:00Z", "2027-01-01T00:00:00Z", true)).getBody();
        assertEquals(1L, created.templateId());
        assertEquals("ACTIVE", created.status());
        assertEquals(50, created.totalBudget());
        assertEquals(0, created.claimed());

        var stopped = controller.changeStatus(principal("ops-1", "platform-operator"),
                created.templateId(), new CouponAdminController.StatusRequest("STOPPED")).getBody();
        assertEquals("STOPPED", stopped.status());

        assertThrows(IllegalArgumentException.class, () -> controller.createTemplate(
                principal("ops-1", "platform-operator"),
                new CouponAdminController.CreateTemplateRequest("坏窗口", 1000L, 1, 10,
                        "2027-01-01T00:00:00Z", "2026-01-01T00:00:00Z", false)));
        assertThrows(IllegalArgumentException.class, () -> controller.changeStatus(
                principal("ops-1", "platform-operator"), created.templateId(),
                new CouponAdminController.StatusRequest("DELETED")));
    }

    @Test
    void instancesAndLedgerAreReadableByOperators() {
        long templateId = coupons.createTemplate(new CouponAdminRepository.CreateTemplate("券",
                1000L, 1, 10, Instant.parse("2026-01-01T00:00:00Z"),
                Instant.parse("2027-01-01T00:00:00Z"), false));
        coupons.instance = new CouponAdminRepository.Instance(501L, templateId, "buyer-1",
                "AVAILABLE", null, Instant.parse("2027-01-01T00:00:00Z"),
                Instant.parse("2026-12-01T00:00:00Z"));
        coupons.entries.add(new CouponAdminRepository.LedgerEntry(1L, 501L, "CLAIMED", null,
                "claim-1", null, Instant.parse("2026-12-01T00:00:00Z")));

        var rows = controller.instances(principal("ops-1", "platform-operator"), templateId,
                null, 100).getBody();
        assertEquals(1, rows.size());
        assertEquals(501L, rows.getFirst().couponId());
        var ledger = controller.ledger(principal("ops-1", "platform-operator"), 501L).getBody();
        assertEquals("CLAIMED", ledger.getFirst().event());
    }

    static final class InMemoryCoupons implements CouponAdminRepository {
        final List<Template> templates = new ArrayList<>();
        final List<LedgerEntry> entries = new ArrayList<>();
        Instance instance;

        @Override
        public List<Template> templates() {
            return List.copyOf(templates);
        }

        @Override
        public Template template(long templateId) {
            return templates.stream().filter(t -> t.templateId() == templateId).findFirst()
                    .orElseThrow(java.util.NoSuchElementException::new);
        }

        @Override
        public long createTemplate(CreateTemplate command) {
            long id = templates.size() + 1;
            templates.add(new Template(id, command.name(), command.discountCents(),
                    command.perSubjectLimit(), command.totalBudget(), 0, command.validFrom(),
                    command.validUntil(), "ACTIVE", command.compensable()));
            return id;
        }

        @Override
        public Template changeStatus(long templateId, String status) {
            if (!status.equals("ACTIVE") && !status.equals("STOPPED")) {
                throw new IllegalArgumentException("status must be ACTIVE or STOPPED");
            }
            Template old = template(templateId);
            Template changed = new Template(old.templateId(), old.name(), old.discountCents(),
                    old.perSubjectLimit(), old.totalBudget(), old.claimed(), old.validFrom(),
                    old.validUntil(), status, old.compensable());
            templates.replaceAll(t -> t.templateId() == templateId ? changed : t);
            return changed;
        }

        @Override
        public List<Instance> instances(Long templateId, String status, int limit) {
            if (instance == null) return List.of();
            return List.of(instance);
        }

        @Override
        public List<LedgerEntry> ledger(long instanceId) {
            return entries.stream().filter(e -> e.couponId() == instanceId).toList();
        }
    }
}
