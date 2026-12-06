package com.frostloom.market.merchant;

/** The state was changed by someone else since the caller read it. */
public class OptimisticLockException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public OptimisticLockException(String message) {
        super(message);
    }
}
