package com.frostloom.market.marketing;

import java.time.Instant;
import java.util.List;

/** Platform-operator reads and writes for coupon templates and instances. */
public interface CouponAdminRepository {

    List<Template> templates();

    Template template(long templateId);

    long createTemplate(CreateTemplate command);

    Template changeStatus(long templateId, String status);

    List<Instance> instances(Long templateId, String status, int limit);

    List<LedgerEntry> ledger(long instanceId);

    record CreateTemplate(String name, long discountCents, int perSubjectLimit, int totalBudget,
            Instant validFrom, Instant validUntil, boolean compensable) {
    }

    record Template(long templateId, String name, long discountCents, int perSubjectLimit,
            int totalBudget, int claimed, Instant validFrom, Instant validUntil, String status,
            boolean compensable) {
    }

    record Instance(long couponId, long templateId, String subjectId, String status,
            Long checkoutId, Instant expiresAt, Instant createdAt) {
    }

    record LedgerEntry(long id, long couponId, String event, Long checkoutId,
            String operationId, String detail, Instant createdAt) {
    }
}
