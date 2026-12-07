package com.frostloom.market.trade.messaging.rocketmq;

import java.io.Closeable;
import java.io.IOException;

/**
 * The receive side of the 5.x gRPC client, behind a seam.
 *
 * <p>Production binds it to the vendor {@code SimpleConsumer}; tests drive it
 * with a fake. The seam exists because the interesting behaviour is the
 * acknowledge decision, and that must be provable without a broker.
 */
public interface SeckillMessageSource extends Closeable {

    /** One delivered message: the broker's id and its raw body. */
    record Delivery(String messageId, byte[] body) {
    }

    /**
     * Takes the next message, or returns null when none is available.
     *
     * <p>A message is acknowledged only by {@link #acknowledge}; a source whose
     * acknowledgement never arrives redelivers it, which is exactly the
     * at-least-once contract the worker is written against.
     */
    Delivery receive() throws Exception;

    /** Retires a message the worker accepted; an exception means it stays. */
    void acknowledge(Delivery delivery) throws Exception;

    /**
     * Hands a message back so the broker redelivers it later.
     *
     * <p>A retry outcome must not keep the message in flight: the next
     * {@link #receive} would hand it out again, and a dead dependency would
     * burn the whole batch on one message. Releasing makes it invisible for the
     * broker's retry interval and lets the loop continue with other messages.
     */
    void release(Delivery delivery) throws Exception;

    @Override
    void close() throws IOException;
}
