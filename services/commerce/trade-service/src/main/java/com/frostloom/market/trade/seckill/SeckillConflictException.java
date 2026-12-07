package com.frostloom.market.trade.seckill;

/**
 * A seckill command conflicts with Trade's own authority, deterministically.
 *
 * <p>The allocation is not for this activity, the window has closed, or the
 * allocation has no stock left. None of these can change by redelivering the
 * same message, so a consumer must record the command and acknowledge it rather
 * than retry it forever.
 *
 * <p>It extends {@link IllegalStateException} because it is still a refusal of
 * an operation the caller expected to succeed; the type exists so the transport
 * layer can tell "this message can never work" from "the world is briefly
 * broken" without parsing messages.
 */
public class SeckillConflictException extends IllegalStateException {

    private static final long serialVersionUID = 1L;

    public SeckillConflictException(String message) {
        super(message);
    }
}
