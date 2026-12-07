-- Which AI workspace a subject's entitlement grants go to.
--
-- A workspace is a Billing tenant — API keys, balance, plan and invoices — and
-- it is not owned by the shop the goods came from. The row is the authority
-- Trade resolves a buyer's beneficiary workspace against; a workspace id is
-- never taken from a request body, and a subject with no row simply has no
-- workspace (a plain customer buying physical goods needs none).
--
-- At most one default workspace per subject: a grant names one tenant, and two
-- candidates would let the same purchase credit whichever row was read first.
-- The personal flag is what the first AI purchase is granted to when the buyer
-- has not chosen an organisation.

CREATE TABLE ai_workspace_membership (
    subject_id     VARCHAR(64) NOT NULL,
    workspace_id   BIGINT      NOT NULL,
    workspace_kind VARCHAR(16) NOT NULL COMMENT 'PERSONAL / ORGANIZATION',
    is_default     BOOLEAN     NOT NULL DEFAULT FALSE,
    created_at     TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (subject_id, workspace_id),
    -- One default per subject. MySQL has no partial unique index, so the
    -- service enforces "exactly one default" and this index makes the lookup
    -- that reads it a single key probe.
    KEY idx_ai_workspace_default (subject_id, is_default),
    CONSTRAINT chk_ai_workspace_kind CHECK (workspace_kind IN ('PERSONAL', 'ORGANIZATION'))
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
