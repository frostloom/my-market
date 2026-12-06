package com.frostloom.market.merchant;

/** The result of an authorization query; a reason helps the API answer 403 vs 404. */
public record Decision(boolean allowed, String reason) {

    public static Decision allow() {
        return new Decision(true, "member");
    }

    public static Decision deny(String reason) {
        return new Decision(false, reason);
    }
}
