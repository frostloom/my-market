-- Customer-owned profile, address book and favorites.
--
-- Every row is keyed by the verified Keycloak subject; none of these tables
-- holds a credential. Versions are optimistic locks so two open editors cannot
-- overwrite one another, and addresses stay with the subject even when no
-- active order references them.

CREATE TABLE customer_profile (
    subject_id   VARCHAR(64)  NOT NULL COMMENT 'Keycloak subject; the only identity key',
    email        VARCHAR(255) NOT NULL DEFAULT '',
    display_name VARCHAR(128) NOT NULL DEFAULT '',
    phone        VARCHAR(32)  NOT NULL DEFAULT '',
    avatar_url   VARCHAR(512) NOT NULL DEFAULT '',
    version      BIGINT       NOT NULL DEFAULT 1,
    updated_at   TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (subject_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE customer_address (
    id          BIGINT       NOT NULL AUTO_INCREMENT,
    subject_id  VARCHAR(64)  NOT NULL,
    recipient   VARCHAR(64)  NOT NULL,
    phone       VARCHAR(32)  NOT NULL,
    province    VARCHAR(64)  NOT NULL,
    city        VARCHAR(64)  NOT NULL,
    district    VARCHAR(64)  NOT NULL DEFAULT '',
    detail      VARCHAR(255) NOT NULL,
    label       VARCHAR(32)  NOT NULL DEFAULT '',
    is_default  BOOLEAN      NOT NULL DEFAULT FALSE,
    version     BIGINT       NOT NULL DEFAULT 1,
    created_at  TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at  TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_address_subject (subject_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE customer_favorite (
    subject_id VARCHAR(64) NOT NULL,
    product_id BIGINT      NOT NULL,
    created_at TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (subject_id, product_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
