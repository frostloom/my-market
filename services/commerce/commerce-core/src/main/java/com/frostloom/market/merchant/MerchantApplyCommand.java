package com.frostloom.market.merchant;

/**
 * A merchant onboarding request, as submitted by the applicant.
 *
 * <p>It deliberately has no subject field: the applicant is whoever the
 * verified token names, and a body-supplied subject would let one account
 * open an application in another's name.
 */
public record MerchantApplyCommand(String shopName, String contactPhone) {

    public MerchantApplyCommand {
        if (shopName == null || shopName.isBlank()) {
            throw new IllegalArgumentException("shopName must not be blank");
        }
        if (contactPhone == null || contactPhone.isBlank()) {
            throw new IllegalArgumentException("contactPhone must not be blank");
        }
    }
}
