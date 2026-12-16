package com.frostloom.market.account;

/**
 * Raised when Billing's workspace authority cannot answer.
 *
 * <p>Edge and Trade both fail closed on this: a membership grant or an AI
 * checkout cannot be authorized without the authority that owns membership, and
 * a guessed answer would credit the wrong tenant or admit a forged workspace.
 */
public final class WorkspaceAuthorityUnavailableException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public WorkspaceAuthorityUnavailableException(String message) {
        super(message);
    }

    public WorkspaceAuthorityUnavailableException(String message, Throwable cause) {
        super(message, cause);
    }
}
