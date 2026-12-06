package com.frostloom.market.merchant;

/** The caller is authenticated but not allowed to perform this action. */
public class ForbiddenException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public ForbiddenException(String message) {
        super(message);
    }
}
