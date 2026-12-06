-- Coupon templates, instances and the claim ledger.
--
-- Redis admits a claim and nothing more; these rows are the authority. The
-- instance is the buyer's coupon, the ledger is the movement of every instance
-- through its life, and the claim counters are what the per-subject and
-- per-template limits are checked against — not Redis, which cannot enforce a
-- durable limit.

CREATE TABLE coupon_template (
    id               BIGINT      NOT NULL AUTO_INCREMENT,
    name             VARCHAR(128) NOT NULL,
    discount_cents   BIGINT      NOT NULL,
    per_subject_limit INT        NOT NULL DEFAULT 1,
    total_budget     INT         NOT NULL COMMENT 'how many instances may ever be claimed',
    claimed          INT         NOT NULL DEFAULT 0,
    valid_from       TIMESTAMP   NOT NULL,
    valid_until      TIMESTAMP   NOT NULL,
    status           VARCHAR(16) NOT NULL DEFAULT 'ACTIVE' COMMENT 'ACTIVE / STOPPED',
    compensable      BOOLEAN     NOT NULL DEFAULT FALSE COMMENT 'the frozen rule allows a replacement on a full refund',
    PRIMARY KEY (id),
    CONSTRAINT chk_coupon_template CHECK (discount_cents >= 0 AND per_subject_limit > 0
        AND total_budget >= 0 AND claimed >= 0 AND claimed <= total_budget
        AND valid_until > valid_from)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE coupon_instance (
    id           BIGINT      NOT NULL AUTO_INCREMENT,
    template_id  BIGINT      NOT NULL,
    subject_id   VARCHAR(64) NOT NULL,
    claim_key    VARCHAR(128) NOT NULL COMMENT 'the buyer''s claim command; the deduplicator',
    status       VARCHAR(16) NOT NULL COMMENT 'AVAILABLE / LOCKED / REDEEMED / EXPIRED / VOIDED',
    checkout_id  BIGINT      NULL COMMENT 'the checkout holding the lock',
    locked_at    TIMESTAMP   NULL,
    redeemed_at  TIMESTAMP   NULL,
    expires_at   TIMESTAMP   NOT NULL,
    version      BIGINT      NOT NULL DEFAULT 0,
    created_at   TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    -- A retried claim returns the original instance rather than taking a second.
    UNIQUE KEY uk_coupon_claim (subject_id, template_id, claim_key),
    KEY idx_coupon_instance_subject (subject_id, template_id),
    KEY idx_coupon_instance_checkout (checkout_id),
    CONSTRAINT chk_coupon_instance_expiry CHECK (expires_at > created_at)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- The movement ledger: one row per transition, append-only.
--
-- The instance's status is a projection of the latest ledger row; the ledger is
-- what a reconciliation reads to prove a coupon was never both released and
-- redeemed.
CREATE TABLE coupon_ledger (
    id           BIGINT      NOT NULL AUTO_INCREMENT,
    instance_id  BIGINT      NOT NULL,
    event        VARCHAR(24) NOT NULL COMMENT 'CLAIMED / LOCKED / REDEEMED / RELEASED / EXPIRED / VOIDED / COMPENSATED',
    checkout_id  BIGINT      NULL,
    operation_id VARCHAR(96) NULL COMMENT 'the command that caused this movement',
    detail       VARCHAR(255) NULL,
    created_at   TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_coupon_ledger_instance (instance_id),
    -- One movement of a kind per operation: a retried commit does not append a
    -- second REDEEMED row.
    UNIQUE KEY uk_coupon_ledger_move (instance_id, event, operation_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- A refund's compensation, deduplicated on the refund id.
--
-- The redeemed coupon is never revived; a replacement is a new instance, and
-- this row is what makes a redelivered refund event issue exactly one.
CREATE TABLE coupon_compensation (
    refund_id    BIGINT      NOT NULL,
    instance_id  BIGINT      NOT NULL,
    replacement_id BIGINT    NULL,
    status       VARCHAR(16) NOT NULL COMMENT 'ISSUED / NOT_ALLOWED / PENDING',
    created_at   TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (refund_id, instance_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
