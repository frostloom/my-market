package com.frostloom.market.trade.checkout;

import java.util.OptionalLong;

/**
 * The AI workspace a buyer's entitlement grant is made against.
 *
 * <p>The default workspace comes from the buyer's own mapping, keyed on the
 * verified subject. A checkout may also name an explicit workspace, for a buyer
 * who belongs to several; both paths are checked against Billing's membership
 * authority through {@link #canReceivePurchase}. A physical line has no tenant
 * and asks nothing of this port.
 */
public interface BeneficiaryWorkspacePort {

    OptionalLong workspaceFor(String subjectId);

    /**
     * Answers whether the verified subject may direct an AI purchase to
     * {@code workspaceId}. Billing defines membership and roles; only an active
     * OWNER qualifies.
     */
    boolean canReceivePurchase(String subjectId, long workspaceId);
}
