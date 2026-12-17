-- A preview may produce at most one checkout. Confirm marks it consumed in the
-- same transaction that writes the checkout; a second confirm with a new
-- operation key matches no unconsumed row and is refused.
ALTER TABLE checkout_preview
    ADD COLUMN consumed_at TIMESTAMP NULL DEFAULT NULL;
