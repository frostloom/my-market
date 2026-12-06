package com.frostloom.market.messaging;

/** One participant's read position in one conversation. */
public record ReadCursor(long conversationId, String subjectId, long lastReadSequence) {
}
