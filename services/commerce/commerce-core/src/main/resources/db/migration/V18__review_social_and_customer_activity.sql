-- Verified-purchase product reviews, threaded replies, votes, follows and footprints.
--
-- review_product maps a delivered-line review to the product it describes so
-- a product page can list its published reviews without changing the existing
-- order-line review identity. Product reviews are written by the verified
-- purchase path and published immediately; moderation can still hide/remove.

CREATE TABLE review_product (
    review_id  BIGINT NOT NULL,
    product_id BIGINT NOT NULL,
    PRIMARY KEY (review_id),
    KEY idx_review_product_product (product_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

-- Votes on a review or one of its replies. One subject has one vote per target;
-- a second like is idempotent and switching like -> dislike replaces the row.
CREATE TABLE comment_vote (
    target_type VARCHAR(8)  NOT NULL COMMENT 'REVIEW / REPLY',
    target_id   BIGINT      NOT NULL,
    subject_id  VARCHAR(64) NOT NULL,
    vote        TINYINT     NOT NULL COMMENT '1 like, -1 dislike',
    created_at  TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at  TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (target_type, target_id, subject_id),
    CONSTRAINT chk_comment_vote_value CHECK (vote IN (1, -1))
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE review_reply (
    id               BIGINT        NOT NULL AUTO_INCREMENT,
    review_id        BIGINT        NOT NULL,
    parent_reply_id  BIGINT        NULL COMMENT 'threaded reply target; NULL is a top-level reply',
    author_subject_id VARCHAR(64)  NOT NULL,
    author_name      VARCHAR(128)  NOT NULL DEFAULT '',
    body             VARCHAR(2000) NOT NULL,
    created_at       TIMESTAMP     NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_review_reply_review (review_id, id),
    KEY idx_review_reply_parent (parent_reply_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE customer_follow (
    follower_subject_id VARCHAR(64)  NOT NULL,
    followee_subject_id VARCHAR(64)  NOT NULL,
    followee_display_name VARCHAR(128) NOT NULL DEFAULT '',
    created_at          TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (follower_subject_id, followee_subject_id),
    KEY idx_customer_follow_followee (followee_subject_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;

CREATE TABLE customer_footprint (
    subject_id VARCHAR(64) NOT NULL,
    product_id BIGINT      NOT NULL,
    view_count INT         NOT NULL DEFAULT 1,
    viewed_at  TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (subject_id, product_id),
    KEY idx_customer_footprint_recent (subject_id, viewed_at)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
