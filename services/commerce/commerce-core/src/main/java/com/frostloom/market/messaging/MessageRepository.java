package com.frostloom.market.messaging;

import java.util.List;
import java.util.Optional;

/** Persistence port for messages. */
public interface MessageRepository {

    Optional<DurableMessage> findByClientId(long conversationId, String senderSubjectId,
            String clientMessageId);

    DurableMessage append(long conversationId, String senderSubjectId, String clientMessageId,
            String body, List<String> attachmentRefs);

    List<DurableMessage> after(long conversationId, long afterSequence, int limit);
}
