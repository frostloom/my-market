package com.frostloom.market.marketing;

/**
 * The high-concurrency gate in front of the coupon ledger.
 *
 * <p>This is Redis's only job here: refuse the stampede before it reaches
 * MySQL. Admission is not a claim — a coupon that was admitted and never
 * persisted does not exist, and the retry carries the same claim key.
 */
public interface CouponAdmission {

    boolean admit(String key);
}
