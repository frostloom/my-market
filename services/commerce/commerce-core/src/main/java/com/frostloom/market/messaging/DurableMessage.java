package com.frostloom.market.messaging;

import java.util.List;

/**
 * A message that has been written to MySQL.
 *
 * <p>{@code sequence} is the conversation's durable order — what history is
 * read by and what a read cursor names. The socket only carries a copy of this
 * record; a message the socket showed but the store never kept does not exist.
 */
public record DurableMessage(
        long id,
        long conversationId,
        long sequence,
        String senderSubjectId,
        String body,
        List<String> attachmentRefs,
        String createdAt) {

    public DurableMessage {
        attachmentRefs = List.copyOf(attachmentRefs);
    }
}
