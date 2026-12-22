package com.frostloom.market.catalog;

import java.util.ArrayList;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/**
 * A product draft, as submitted by a shop member.
 *
 * @param aiProduct whether buying this grants an AI entitlement
 * @param entitlementPlanRef the Billing plan an AI product grants; required
 *     exactly when {@code aiProduct} is true
 * @param entitlementKind whether the product grants a one-off credit or
 *     activates a subscription; {@link EntitlementKind#NONE} for physical goods
 * @param images gallery image URLs; http(s) or site-relative paths
 * @param attributes display attributes such as material or capacity
 * @param category merchant-assigned category label; blank defaults to 精选
 */
public record ProductDraftCommand(
        String name, String spec, boolean aiProduct, String entitlementPlanRef,
        EntitlementKind entitlementKind, List<String> images, Map<String, String> attributes,
        String category) {

    public static final int MAX_IMAGES = 8;
    public static final int MAX_ATTRIBUTES = 32;
    public static final int MAX_CATEGORY_LENGTH = 32;

    public ProductDraftCommand {
        if (name == null || name.isBlank()) {
            throw new IllegalArgumentException("name must not be blank");
        }
        if (entitlementKind == null) {
            entitlementKind = EntitlementKind.NONE;
        }
        if (aiProduct == (entitlementKind == EntitlementKind.NONE)) {
            throw new IllegalArgumentException(
                    "an AI product grants an entitlement and a physical product does not");
        }
        images = normalizeImages(images);
        attributes = normalizeAttributes(attributes);
        category = normalizeCategory(category);
    }

    /** A draft without detail media or attributes. */
    public ProductDraftCommand(String name, String spec, boolean aiProduct,
            String entitlementPlanRef, EntitlementKind entitlementKind) {
        this(name, spec, aiProduct, entitlementPlanRef, entitlementKind, List.of(), Map.of(),
                Product.DEFAULT_CATEGORY);
    }

    /** A draft with detail media and attributes, before categories were added. */
    public ProductDraftCommand(String name, String spec, boolean aiProduct,
            String entitlementPlanRef, EntitlementKind entitlementKind, List<String> images,
            Map<String, String> attributes) {
        this(name, spec, aiProduct, entitlementPlanRef, entitlementKind, images, attributes,
                Product.DEFAULT_CATEGORY);
    }

    private static String normalizeCategory(String raw) {
        if (raw == null || raw.isBlank()) {
            return Product.DEFAULT_CATEGORY;
        }
        String trimmed = raw.trim();
        if (trimmed.length() > MAX_CATEGORY_LENGTH) {
            throw new IllegalArgumentException(
                    "category must be at most " + MAX_CATEGORY_LENGTH + " characters");
        }
        return trimmed;
    }

    private static List<String> normalizeImages(List<String> raw) {
        if (raw == null || raw.isEmpty()) {
            return List.of();
        }
        if (raw.size() > MAX_IMAGES) {
            throw new IllegalArgumentException("a product may have at most " + MAX_IMAGES + " images");
        }
        List<String> normalized = new ArrayList<>();
        for (String image : raw) {
            if (image == null || image.isBlank()) {
                throw new IllegalArgumentException("image URLs must not be blank");
            }
            String trimmed = image.trim();
            boolean allowed = trimmed.startsWith("http://") || trimmed.startsWith("https://")
                    || (trimmed.startsWith("/") && !trimmed.startsWith("//"));
            if (!allowed || trimmed.length() > 512) {
                throw new IllegalArgumentException(
                        "image URL must be http(s) or a site-relative path of at most 512 characters");
            }
            normalized.add(trimmed);
        }
        return List.copyOf(normalized);
    }

    private static Map<String, String> normalizeAttributes(Map<String, String> raw) {
        if (raw == null || raw.isEmpty()) {
            return Map.of();
        }
        if (raw.size() > MAX_ATTRIBUTES) {
            throw new IllegalArgumentException(
                    "a product may have at most " + MAX_ATTRIBUTES + " attributes");
        }
        Map<String, String> normalized = new LinkedHashMap<>();
        for (Map.Entry<String, String> entry : raw.entrySet()) {
            String key = entry.getKey() == null ? "" : entry.getKey().trim();
            String value = entry.getValue() == null ? "" : entry.getValue().trim();
            if (key.isEmpty() || key.length() > 64) {
                throw new IllegalArgumentException(
                        "attribute keys must be non-blank and at most 64 characters");
            }
            if (value.length() > 255) {
                throw new IllegalArgumentException(
                        "attribute values must be at most 255 characters");
            }
            normalized.put(key, value);
        }
        return Collections.unmodifiableMap(normalized);
    }
}
