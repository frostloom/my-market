-- After-sale commands get a client idempotency key.
--
-- V5 keyed a buyer command on (subject_id, line_id, reason, quantity). That
-- conflates two different things: a retried command (same logical request sent
-- twice) and a genuinely second request that happens to have the same reason
-- and size. A buyer refunding two of a line's three units, one reason each,
-- got the first request back on the second call — no error, no refund.
--
-- The key is now the buyer's idempotency token, the same shape reviews, drafts
-- and messages already use. A retry carries the same key and returns the
-- original; a new request carries a new key and is a new request.
--
-- `request_ref` is the stable channel/Billing reference, minted once per
-- request as `mall-refund:<id>`. V5 used `mall-refund:<lineId>:<quantity>`,
-- which two same-sized refunds on one line shared, making the second a silent
-- channel no-op while the ledger recorded it as paid.

ALTER TABLE after_sale_request
    ADD COLUMN command_key VARCHAR(128) NULL COMMENT 'the buyer''s idempotency token' AFTER reason,
    ADD COLUMN request_ref VARCHAR(96) NULL COMMENT 'the stable refund reference, mall-refund:<id>' AFTER command_key;

-- Existing rows (there are none before this migration in a fresh schema) get a
-- deterministic key so the new unique index can be created NOT NULL-safe.
UPDATE after_sale_request SET command_key = CONCAT('legacy:', id) WHERE command_key IS NULL;

ALTER TABLE after_sale_request
    MODIFY command_key VARCHAR(128) NOT NULL,
    DROP INDEX uk_after_sale_command,
    ADD UNIQUE KEY uk_after_sale_command (subject_id, command_key);
