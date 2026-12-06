package com.frostloom.market.trade.checkout;

import java.util.OptionalLong;

/**
 * The AI tenant a buyer's entitlement grant is made against.
 *
 * <p>It is the buyer's own workspace, resolved from the verified subject — never
 * a workspace id from the request body. A physical line has no tenant and asks
 * nothing of this port.
 */
public interface BeneficiaryWorkspacePort {

    OptionalLong workspaceFor(String subjectId);
}
