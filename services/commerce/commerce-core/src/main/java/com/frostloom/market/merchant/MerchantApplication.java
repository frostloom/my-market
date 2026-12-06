package com.frostloom.market.merchant;

/**
 * An onboarding application row.
 *
 * @param version the optimistic-lock version the reviewer saw
 */
public record MerchantApplication(
        long id,
        String subjectId,
        String shopName,
        String contactPhone,
        ApplicationStatus status,
        long version) {
}
