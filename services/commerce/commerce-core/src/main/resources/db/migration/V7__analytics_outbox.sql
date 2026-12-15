-- Durable analytics facts, written in the same transaction as the business state.
--
-- Every row carries the complete shared envelope (`docs/contracts/async-envelope.schema.json`)
-- so the Kafka relay only forwards immutable bytes with a stable event_id.
-- The table lives in Commerce Core's schema because both the commerce account
-- (coupon/review authorities) and the trade account (order/payment/refund)
-- write it; commerce-grant.sh grants the trade account INSERT/SELECT/UPDATE for
-- its own facts and for running the relay. Without a broker the rows stay
-- PENDING; a missing analytics pipeline never rolls back a payment or an order.
CREATE TABLE analytics_outbox (
    event_id       VARCHAR(160) NOT NULL COMMENT 'stable envelope event_id; redelivery reuses it',
    topic          VARCHAR(96)  NOT NULL COMMENT 'Kafka topic the envelope is published to',
    partition_key  VARCHAR(128) NOT NULL COMMENT 'Kafka message key',
    event_type     VARCHAR(64)  NOT NULL,
    domain_owner   VARCHAR(32)  NOT NULL,
    occurred_at    TIMESTAMP(3) NOT NULL,
    envelope_json  JSON         NOT NULL COMMENT 'complete shared envelope v1',
    status         VARCHAR(16)  NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING / SENT',
    attempts       INT          NOT NULL DEFAULT 0,
    created_at     TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    sent_at        TIMESTAMP(3) NULL,
    PRIMARY KEY (event_id),
    KEY idx_analytics_outbox_pending (status, created_at, event_id),
    CONSTRAINT chk_analytics_outbox_attempts CHECK (attempts >= 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
