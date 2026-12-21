package com.frostloom.market.edge.media;

/** An upload exceeded the 2 MiB media limit and answers 413. */
public class MediaTooLargeException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public MediaTooLargeException(String message) {
        super(message);
    }
}
