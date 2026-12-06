-- Account, merchant and shop, keyed by the Keycloak subject.
--
-- No credential column exists anywhere in this schema: Keycloak owns the
-- password, the session and the token. Commerce stores the subject id as a
-- reference and nothing that could become a second identity authority.
--
-- Version columns are the optimistic-lock token the application reads and
-- writes back. A reviewer who saw version N may only act while the row is
-- still at N; two reviewers on the same screen cannot both win.

CREATE TABLE merchant_application (
    id            BIGINT       NOT NULL AUTO_INCREMENT,
    subject_id    VARCHAR(64)  NOT NULL COMMENT 'Keycloak subject; the applicant',
    shop_name     VARCHAR(128) NOT NULL,
    contact_phone VARCHAR(32)  NOT NULL,
    status        VARCHAR(16)  NOT NULL COMMENT 'PENDING / APPROVED / REJECTED',
    version       BIGINT       NOT NULL DEFAULT 1,
    created_at    TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at    TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    -- One pending application per subject. A unique index cannot express a
    -- partial condition portably, so the service enforces it inside the
    -- transaction and this index keeps the common lookup fast.
    KEY idx_application_subject_status (subject_id, status)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE merchant (
    id         BIGINT      NOT NULL AUTO_INCREMENT,
    subject_id VARCHAR(64) NOT NULL COMMENT 'Keycloak subject of the owner',
    name       VARCHAR(128) NOT NULL,
    status     VARCHAR(16) NOT NULL COMMENT 'ACTIVE / SUSPENDED',
    version    BIGINT      NOT NULL DEFAULT 1,
    created_at TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_merchant_subject (subject_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE shop (
    id          BIGINT      NOT NULL AUTO_INCREMENT,
    merchant_id BIGINT      NOT NULL,
    name        VARCHAR(128) NOT NULL,
    status      VARCHAR(16) NOT NULL COMMENT 'ACTIVE / CLOSED',
    version     BIGINT      NOT NULL DEFAULT 1,
    created_at  TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_shop_merchant (merchant_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- Shop membership is the authority for shop-level rights, and it is read on
-- every request rather than copied into a token. That is what makes removing
-- a member take effect immediately instead of at token expiry.
--
-- A subject may hold different roles in different shops: the primary key is
-- (subject_id, shop_id), so owning shop 10 and staffing shop 20 is two rows,
-- not one role that leaks across shops.
CREATE TABLE shop_membership (
    subject_id VARCHAR(64) NOT NULL,
    shop_id    BIGINT      NOT NULL,
    role       VARCHAR(16) NOT NULL COMMENT 'OWNER / STAFF',
    created_at TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (subject_id, shop_id),
    KEY idx_membership_shop (shop_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
