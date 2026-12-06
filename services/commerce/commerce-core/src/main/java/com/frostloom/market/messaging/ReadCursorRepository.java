package com.frostloom.market.messaging;

import java.util.Optional;

/** Persistence port for read cursors, keyed by participant. */
public interface ReadCursorRepository {

    void save(ReadCursor cursor);

    Optional<ReadCursor> find(long conversationId, String subjectId);
}
