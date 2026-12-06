-- The entitlement kind a product grants.
--
-- `ai_product` says whether buying this grants an entitlement; this says which
-- kind. The two are not the same fact: a one-off credit and a subscription are
-- both AI products, and they are delivered by different executors. The kind is
-- stored rather than derived from the plan reference because the reference is
-- a free-form string owned by Billing.
--
-- The CHECK restates the application rule at the storage layer: a product
-- grants an entitlement exactly when it is an AI product, so a direct insert
-- cannot create a physical product that credits a tenant or an AI product that
-- ships nothing.

ALTER TABLE product
    ADD COLUMN entitlement_kind VARCHAR(16) NOT NULL DEFAULT 'NONE'
        COMMENT 'NONE / CREDIT / SUBSCRIPTION';

-- Products created before this migration are AI products by the old rule, and
-- the old rule only ever meant "grant a credit": subscriptions did not exist.
UPDATE product SET entitlement_kind = 'CREDIT' WHERE ai_product = 1;

ALTER TABLE product
    ADD CONSTRAINT chk_product_entitlement_kind
        CHECK ((entitlement_kind = 'NONE') = (ai_product = 0)),
    ADD CONSTRAINT chk_product_entitlement_known
        CHECK (entitlement_kind IN ('NONE', 'CREDIT', 'SUBSCRIPTION'));
