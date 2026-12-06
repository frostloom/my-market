package com.frostloom.market.messaging;

import java.util.List;

/**
 * The shop's currently contactable subjects.
 *
 * <p>Read again when a draft is opened: the shop's member list changes, and a
 * snapshot taken at draft time is not a permanent grant.
 */
public interface ShopContactDirectory {

    List<String> contactableSubjects(long shopId);
}
