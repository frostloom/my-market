package com.frostloom.market.messaging;

import com.frostloom.market.analytics.AnalyticsFactOutbox;
import com.frostloom.market.analytics.CommerceFacts;
import com.frostloom.market.analytics.ConditionalUpdate;
import java.sql.PreparedStatement;
import java.sql.Statement;
import java.time.Clock;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.support.KeyHolder;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * JDBC persistence for conversations and messages.
 *
 * <p>Opening and blocking are single conditional statements that move the
 * status and write the participant snapshot or blocker together, so a reader
 * never sees ACTIVE with a stale participant list. A message's sequence is
 * allocated inside the conversation's own row lock, which is what makes it a
 * durable order and not a wall clock.
 */
public final class JdbcMessagingStore implements ConversationRepository, MessageRepository,
        ReadCursorRepository, AutoCloseable {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;
    private final AnalyticsFactOutbox facts;
    private final Clock clock;

    public JdbcMessagingStore(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcMessagingStore(DataSource dataSource) {
        this(dataSource, AnalyticsFactOutbox.none(), Clock.systemUTC());
    }

    public JdbcMessagingStore(DataSource dataSource, AnalyticsFactOutbox facts) {
        this(dataSource, facts, Clock.systemUTC());
    }

    public JdbcMessagingStore(DataSource dataSource, AnalyticsFactOutbox facts, Clock clock) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.transaction = new TransactionTemplate(new DataSourceTransactionManager(dataSource));
        this.facts = facts;
        this.clock = clock;
    }

    @Override
    public void close() {
        // JdbcTemplate holds no connection of its own.
    }

    // ---- conversations ----

    @Override
    public Optional<Long> findDraftKey(String subjectId, String contextKind, long contextRef,
            String idemKey) {
        List<Long> ids = jdbc.query(
                "SELECT id FROM conversation WHERE initiator_subject_id = ? AND context_kind = ?"
                        + " AND context_ref = ? AND command_key = ?",
                (rs, rowNum) -> rs.getLong("id"), subjectId, contextKind, contextRef, idemKey);
        return ids.stream().findFirst();
    }

    @Override
    public long insert(Conversation conversation) {
        try {
            Long inserted = transaction.execute(status -> {
                KeyHolder keys = new GeneratedKeyHolder();
                jdbc.update(connection -> {
                    PreparedStatement statement = connection.prepareStatement(
                            "INSERT INTO conversation (initiator_subject_id, context_kind, context_ref,"
                                    + " shop_id, status, blocked_by, workspace_id, command_key, version)"
                                    + " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
                            Statement.RETURN_GENERATED_KEYS);
                    statement.setString(1, conversation.initiatorSubjectId());
                    statement.setString(2, conversation.contextKind());
                    statement.setLong(3, conversation.contextRef());
                    statement.setLong(4, conversation.shopId());
                    statement.setString(5, conversation.status());
                    statement.setString(6, conversation.blockedBy());
                    statement.setString(7, conversation.workspaceId());
                    statement.setString(8, conversation.commandKey());
                    statement.setLong(9, conversation.version());
                    return statement;
                }, keys);
                long conversationId = keys.getKey().longValue();
                for (String participant : conversation.participants()) {
                    addParticipant(conversationId, participant);
                }
                facts.record(CommerceFacts.conversationDraftCreated(conversationId,
                        conversation.shopId(), conversation.initiatorSubjectId(),
                        clock.instant()));
                return conversationId;
            });
            return inserted == null ? 0L : inserted;
        } catch (DuplicateKeyException replay) {
            return findDraftKey(conversation.initiatorSubjectId(), conversation.contextKind(),
                    conversation.contextRef(), conversation.commandKey())
                    .orElseThrow(() -> new IllegalStateException(
                            "a duplicate draft with no original row", replay));
        }
    }

    @Override
    public Optional<Conversation> find(long conversationId) {
        List<Conversation> rows = jdbc.query(
                "SELECT id, initiator_subject_id, context_kind, context_ref, shop_id, status,"
                        + " blocked_by, workspace_id, version, command_key FROM conversation"
                        + " WHERE id = ?",
                (rs, rowNum) -> new Conversation(rs.getLong("id"),
                        rs.getString("initiator_subject_id"), rs.getString("context_kind"),
                        rs.getLong("context_ref"), rs.getLong("shop_id"), rs.getString("status"),
                        participants(rs.getLong("id")), rs.getString("blocked_by"),
                        rs.getString("workspace_id"), rs.getLong("version"),
                        rs.getString("command_key")),
                conversationId);
        return rows.stream().findFirst();
    }

    @Override
    public List<Conversation> findByParticipant(String subjectId) {
        // One query for the heads, one for their participants: a per-row lookup
        // would be a query per conversation on a page that lists many.
        List<Conversation> heads = jdbc.query(
                "SELECT c.id, c.initiator_subject_id, c.context_kind, c.context_ref, c.shop_id,"
                        + " c.status, c.blocked_by, c.workspace_id, c.version, c.command_key"
                        + " FROM conversation c"
                        + " JOIN conversation_participant p ON p.conversation_id = c.id"
                        + " WHERE p.subject_id = ? ORDER BY c.id DESC",
                (rs, rowNum) -> new Conversation(rs.getLong("id"),
                        rs.getString("initiator_subject_id"), rs.getString("context_kind"),
                        rs.getLong("context_ref"), rs.getLong("shop_id"), rs.getString("status"),
                        List.of(), rs.getString("blocked_by"), rs.getString("workspace_id"),
                        rs.getLong("version"), rs.getString("command_key")),
                subjectId);
        if (heads.isEmpty()) {
            return List.of();
        }
        String placeholders = String.join(",",
                heads.stream().map(head -> "?").toList());
        Map<Long, List<String>> byConversation = new LinkedHashMap<>();
        jdbc.query("SELECT conversation_id, subject_id FROM conversation_participant"
                        + " WHERE conversation_id IN (" + placeholders + ") ORDER BY subject_id",
                rs -> {
                    byConversation.computeIfAbsent(rs.getLong("conversation_id"),
                                    key -> new ArrayList<>())
                            .add(rs.getString("subject_id"));
                },
                heads.stream().map(Conversation::id).toArray());
        return heads.stream()
                .map(head -> head.withParticipants(
                        byConversation.getOrDefault(head.id(), List.of()), head.version()))
                .toList();
    }

    @Override
    public boolean open(long conversationId, List<String> participants, long expectedVersion) {
        return ConditionalUpdate.record(transaction,
                () -> jdbc.update(
                        "UPDATE conversation SET status = 'ACTIVE', version = version + 1"
                                + " WHERE id = ? AND status = 'DRAFT' AND version = ?",
                        conversationId, expectedVersion),
                () -> {
                    for (String participant : participants) {
                        addParticipant(conversationId, participant);
                    }
                    Conversation opened = find(conversationId).orElseThrow(() ->
                            new IllegalStateException("opened conversation " + conversationId
                                    + " disappeared"));
                    facts.record(CommerceFacts.conversationInitiated(conversationId,
                            opened.initiatorSubjectId(), opened.shopId(), opened.version(),
                            clock.instant()));
                });
    }

    @Override
    public boolean moveStatus(long conversationId, String from, String to, long expectedVersion) {
        return jdbc.update(
                "UPDATE conversation SET status = ?, version = version + 1,"
                        + " blocked_by = CASE WHEN ? = 'ACTIVE' THEN NULL ELSE blocked_by END"
                        + " WHERE id = ? AND status = ? AND version = ?",
                to, to, conversationId, from, expectedVersion) > 0;
    }

    @Override
    public boolean block(long conversationId, String blockedBy, long expectedVersion) {
        return jdbc.update(
                "UPDATE conversation SET status = 'BLOCKED', blocked_by = ?, version = version + 1"
                        + " WHERE id = ? AND status = 'ACTIVE' AND version = ?",
                blockedBy, conversationId, expectedVersion) > 0;
    }

    private void addParticipant(long conversationId, String subjectId) {
        try {
            jdbc.update("INSERT INTO conversation_participant (conversation_id, subject_id)"
                    + " VALUES (?, ?)", conversationId, subjectId);
        } catch (DuplicateKeyException alreadyParticipant) {
            // The snapshot is a set; a replayed open adds nothing.
        }
    }

    private List<String> participants(long conversationId) {
        return jdbc.query(
                "SELECT subject_id FROM conversation_participant WHERE conversation_id = ?"
                        + " ORDER BY subject_id",
                (rs, rowNum) -> rs.getString("subject_id"), conversationId);
    }

    // ---- messages ----

    @Override
    public Optional<DurableMessage> findByClientId(long conversationId, String senderSubjectId,
            String clientMessageId) {
        List<DurableMessage> rows = jdbc.query(
                "SELECT id, conversation_id, sequence_no, sender_subject_id, body, attachment_refs,"
                        + " created_at FROM conversation_message WHERE conversation_id = ?"
                        + " AND sender_subject_id = ? AND client_message_id = ?",
                (rs, rowNum) -> map(rs), conversationId, senderSubjectId, clientMessageId);
        return rows.stream().findFirst();
    }

    /**
     * Appends a message.
     *
     * <p>The sequence is the conversation's next number under the row lock
     * {@code SELECT ... FOR UPDATE} takes on the conversation. Two concurrent
     * sends therefore serialise on the conversation and get consecutive
     * sequences, which is what history is ordered by. A duplicate client
     * message id is a replay and returns the stored row.
     */
    @Override
    public DurableMessage append(long conversationId, String senderSubjectId,
            String clientMessageId, String body, List<String> attachmentRefs) {
        try {
            return transaction.execute(status -> {
                jdbc.queryForObject(
                        "SELECT id FROM conversation WHERE id = ? FOR UPDATE",
                        Long.class, conversationId);
                Long next = jdbc.queryForObject(
                        "SELECT COALESCE(MAX(sequence_no), 0) + 1 FROM conversation_message"
                                + " WHERE conversation_id = ?",
                        Long.class, conversationId);
                long sequence = next == null ? 1 : next;
                KeyHolder keys = new GeneratedKeyHolder();
                jdbc.update(connection -> {
                    PreparedStatement statement = connection.prepareStatement(
                            "INSERT INTO conversation_message (conversation_id, sequence_no,"
                                    + " sender_subject_id, client_message_id, body, attachment_refs)"
                                    + " VALUES (?, ?, ?, ?, ?, ?)",
                            Statement.RETURN_GENERATED_KEYS);
                    statement.setLong(1, conversationId);
                    statement.setLong(2, sequence);
                    statement.setString(3, senderSubjectId);
                    statement.setString(4, clientMessageId);
                    statement.setString(5, body);
                    statement.setString(6, String.join(",", attachmentRefs));
                    return statement;
                }, keys);
                long id = keys.getKey().longValue();
                String createdAt = jdbc.queryForObject(
                        "SELECT created_at FROM conversation_message WHERE id = ?",
                        (rs, rowNum) -> createdAt(rs), id);
                return new DurableMessage(id, conversationId, sequence,
                        senderSubjectId, body, attachmentRefs, createdAt);
            });
        } catch (DuplicateKeyException replay) {
            return findByClientId(conversationId, senderSubjectId, clientMessageId)
                    .orElseThrow(() -> new IllegalStateException(
                            "a duplicate message with no original row", replay));
        }
    }

    @Override
    public List<DurableMessage> after(long conversationId, long afterSequence, int limit) {
        return jdbc.query(
                "SELECT id, conversation_id, sequence_no, sender_subject_id, body, attachment_refs,"
                        + " created_at FROM conversation_message WHERE conversation_id = ?"
                        + " AND sequence_no > ? ORDER BY sequence_no LIMIT ?",
                (rs, rowNum) -> map(rs), conversationId, afterSequence, limit);
    }

    private static DurableMessage map(java.sql.ResultSet rs) throws java.sql.SQLException {
        String refs = rs.getString("attachment_refs");
        List<String> attachments = refs == null || refs.isBlank()
                ? List.of()
                : Arrays.asList(refs.split(","));
        return new DurableMessage(rs.getLong("id"), rs.getLong("conversation_id"),
                rs.getLong("sequence_no"), rs.getString("sender_subject_id"), rs.getString("body"),
                attachments, createdAt(rs));
    }

    private static String createdAt(java.sql.ResultSet rs) throws java.sql.SQLException {
        java.sql.Timestamp created = rs.getTimestamp("created_at");
        return created == null ? null : created.toInstant().toString();
    }

    // ---- read cursors ----

    @Override
    public void save(ReadCursor cursor) {
        jdbc.update("INSERT INTO conversation_read_cursor"
                        + " (conversation_id, subject_id, last_read_sequence) VALUES (?, ?, ?)"
                        + " ON DUPLICATE KEY UPDATE last_read_sequence = GREATEST("
                        + "last_read_sequence, VALUES(last_read_sequence))",
                cursor.conversationId(), cursor.subjectId(), cursor.lastReadSequence());
    }

    @Override
    public Optional<ReadCursor> find(long conversationId, String subjectId) {
        List<ReadCursor> rows = jdbc.query(
                "SELECT conversation_id, subject_id, last_read_sequence"
                        + " FROM conversation_read_cursor WHERE conversation_id = ?"
                        + " AND subject_id = ?",
                (rs, rowNum) -> new ReadCursor(rs.getLong("conversation_id"),
                        rs.getString("subject_id"), rs.getLong("last_read_sequence")),
                conversationId, subjectId);
        return rows.stream().findFirst();
    }

    private static DataSource dataSource(String url, String username, String password) {
        org.springframework.jdbc.datasource.DriverManagerDataSource source =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }
}
