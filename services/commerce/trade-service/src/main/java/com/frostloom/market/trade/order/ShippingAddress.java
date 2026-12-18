package com.frostloom.market.trade.order;

/** Immutable shipping address snapshot stored with an order. */
public record ShippingAddress(
        long addressId,
        String recipient,
        String phone,
        String province,
        String city,
        String district,
        String detail,
        String label) {

    public ShippingAddress {
        if (addressId <= 0) {
            throw new IllegalArgumentException("addressId must be positive");
        }
        recipient = required(recipient, "recipient");
        phone = required(phone, "phone");
        province = required(province, "province");
        city = required(city, "city");
        district = optional(district);
        detail = required(detail, "detail");
        label = optional(label);
    }

    private static String required(String value, String name) {
        String clean = value == null ? "" : value.trim();
        if (clean.isEmpty()) {
            throw new IllegalArgumentException(name + " must not be blank");
        }
        return clean;
    }

    private static String optional(String value) {
        return value == null ? "" : value.trim();
    }
}
