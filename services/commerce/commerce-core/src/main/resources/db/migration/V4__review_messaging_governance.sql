-- Reviews, messaging and governance.
--
-- Three authorities live here, each in its own tables:
--
--   * Review is keyed by a delivered order line. The purchase fact comes from
--     Trade through a port, never a cross-schema join; the verified badge is a
--     stored derivation of that fact, not a caller-supplied field.
--   * Messaging is an isolated tablespace: MySQL is the authority for the
--     message and the read permission, and the socket only carries a copy.
--   * Reports are the governance state machine over reviews and messages; the
--     evidence is an immutable reference captured at submit.

CREATE TABLE review (
    id                BIGINT       NOT NULL AUTO_INCREMENT,
    subject_id        VARCHAR(64)  NOT NULL COMMENT 'the buyer who wrote it',
    order_id          BIGINT       NOT NULL,
    line_id           BIGINT       NOT NULL,
    shop_id           BIGINT       NOT NULL COMMENT 'the shop that sold the line',
    rating            TINYINT      NOT NULL,
    text              VARCHAR(2000) NOT NULL,
    verified_purchase TINYINT(1)   NOT NULL COMMENT 'derived from the purchase fact',
    status            VARCHAR(20)  NOT NULL COMMENT 'PENDING_MODERATION / PUBLISHED / HIDDEN / REJECTED / REMOVED',
    merchant_reply    VARCHAR(2000) NULL,
    command_key       VARCHAR(128) NOT NULL COMMENT 'the buyer''s submit command; the deduplicator',
    version           BIGINT       NOT NULL DEFAULT 1,
    created_at        TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at        TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    -- One review per delivered line, and a retried command returns the same
    -- row rather than taking a second. The two keys are deliberately separate:
    -- the first stops a second review, the second makes a replay a no-op.
    UNIQUE KEY uk_review_line (order_id, line_id, subject_id),
    UNIQUE KEY uk_review_command (subject_id, order_id, line_id, command_key),
    KEY idx_review_shop_status (shop_id, status),
    CONSTRAINT chk_review_rating CHECK (rating BETWEEN 1 AND 5)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- A conversation is keyed by the object it is about: a product, an order or an
-- after-sale case. The participant snapshot is written at open from the shop's
-- current contact list; it is a snapshot, not a permanent grant, and the
-- workspace_id below is a billing mapping that grants nothing.
CREATE TABLE conversation (
    id                  BIGINT      NOT NULL AUTO_INCREMENT,
    initiator_subject_id VARCHAR(64) NOT NULL,
    context_kind        VARCHAR(16) NOT NULL COMMENT 'PRODUCT / ORDER / AFTER_SALE',
    context_ref         BIGINT      NOT NULL,
    shop_id             BIGINT      NOT NULL,
    status              VARCHAR(16) NOT NULL COMMENT 'DRAFT / ACTIVE / BLOCKED / CLOSED / PURGED',
    blocked_by          VARCHAR(64) NULL COMMENT 'the participant who set the block',
    workspace_id        VARCHAR(64) NULL COMMENT 'AI tenant mapping; grants no chat permission',
    command_key         VARCHAR(128) NOT NULL COMMENT 'the initiator''s create command; the deduplicator',
    version             BIGINT      NOT NULL DEFAULT 1,
    created_at          TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    -- A retried create returns the conversation that already exists.
    UNIQUE KEY uk_conversation_command (initiator_subject_id, context_kind, context_ref, command_key),
    KEY idx_conversation_shop (shop_id, status)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE conversation_participant (
    conversation_id BIGINT      NOT NULL,
    subject_id      VARCHAR(64) NOT NULL,
    added_at        TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (conversation_id, subject_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The durable message. Its sequence is the conversation's read order and what
-- a read cursor names; the socket's copy is not consulted for history.
CREATE TABLE conversation_message (
    id                  BIGINT       NOT NULL AUTO_INCREMENT,
    conversation_id     BIGINT       NOT NULL,
    sequence_no         BIGINT       NOT NULL COMMENT 'the conversation''s durable order',
    sender_subject_id   VARCHAR(64)  NOT NULL,
    client_message_id   VARCHAR(128) NOT NULL COMMENT 'the client''s send command; the deduplicator',
    body                VARCHAR(4000) NOT NULL,
    attachment_refs     VARCHAR(2000) NOT NULL DEFAULT '' COMMENT 'comma-separated authorized references',
    created_at          TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    -- A retried send returns the stored message instead of a second one.
    UNIQUE KEY uk_message_client (conversation_id, sender_subject_id, client_message_id),
    UNIQUE KEY uk_message_sequence (conversation_id, sequence_no),
    KEY idx_message_conversation (conversation_id, sequence_no)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- One participant's read position. Keyed by participant so two readers of the
-- same conversation never share a cursor.
CREATE TABLE conversation_read_cursor (
    conversation_id     BIGINT      NOT NULL,
    subject_id          VARCHAR(64) NOT NULL,
    last_read_sequence  BIGINT      NOT NULL DEFAULT 0,
    updated_at          TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (conversation_id, subject_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- A report against a review or a message. The evidence reference is fixed at
-- submit; the status moves through submitted → in_review → actioned/rejected →
-- appealed → closed and never backwards.
CREATE TABLE governance_report (
    id                  BIGINT       NOT NULL AUTO_INCREMENT,
    reporter_subject_id VARCHAR(64)  NOT NULL,
    target_type         VARCHAR(16)  NOT NULL COMMENT 'REVIEW / MESSAGE',
    target_id           BIGINT       NOT NULL,
    shop_id             BIGINT       NOT NULL COMMENT 'the reported content''s shop, for impartiality',
    reason              VARCHAR(255) NOT NULL,
    evidence_ref        VARCHAR(255) NOT NULL COMMENT 'immutable reference captured at submit',
    status              VARCHAR(16)  NOT NULL COMMENT 'submitted / in_review / actioned / rejected / appealed / closed',
    command_key         VARCHAR(128) NOT NULL COMMENT 'the reporter''s submit command; the deduplicator',
    created_at          TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    UNIQUE KEY uk_report_command (reporter_subject_id, target_type, target_id, reason, command_key),
    KEY idx_report_target (target_type, target_id),
    KEY idx_report_status (status)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The audit trail. Append-only: a moderation decision that cannot name its
-- actor cannot be appealed against or explained.
CREATE TABLE governance_audit (
    id                BIGINT       NOT NULL AUTO_INCREMENT,
    actor_subject_id  VARCHAR(64)  NOT NULL,
    object_type       VARCHAR(32)  NOT NULL COMMENT 'review / conversation / report',
    object_id         BIGINT       NOT NULL,
    action            VARCHAR(64)  NOT NULL COMMENT 'a stable verb such as review.publish',
    detail            VARCHAR(1000) NULL,
    created_at        TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_audit_object (object_type, object_id),
    KEY idx_audit_actor (actor_subject_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
