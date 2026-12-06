-- Every ledger movement that carries an idempotency key gets a row.
--
-- `stockIn` and `returnAllocation` used to accept an `idemKey` and ignore it:
-- a retried goods receipt doubled the stock, and a retried return credited the
-- allocation twice. The reservation path was already idempotent because it
-- owns a row; these two movements have no row of their own, so this table is
-- that row.
--
-- The key is scoped by movement kind: a receipt and a return may legitimately
-- reuse a client key, and they are different movements. The unique index is
-- what makes a concurrent retry lose at the insert rather than both commit;
-- the loser rolls back its ledger update with the insert.

CREATE TABLE inventory_movement (
    id            BIGINT       NOT NULL AUTO_INCREMENT,
    movement_kind VARCHAR(24)  NOT NULL COMMENT 'STOCK_IN / ALLOCATION_RETURN',
    idem_key      VARCHAR(128) NOT NULL COMMENT 'the caller''s idempotency token',
    sku_id        BIGINT       NOT NULL,
    quantity      BIGINT       NOT NULL,
    reference_id  BIGINT       NULL COMMENT 'the allocation id for a return',
    created_at    TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    UNIQUE KEY uk_movement_idem (movement_kind, idem_key),
    CONSTRAINT chk_movement_positive CHECK (quantity > 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
