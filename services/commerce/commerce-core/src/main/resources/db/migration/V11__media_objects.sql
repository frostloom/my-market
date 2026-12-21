-- Media objects uploaded from the browser.
--
-- The id is an opaque UUID returned as a capability URL; images embedded in
-- <img> tags cannot attach a bearer header, so GET is public while POST requires
-- a verified subject. Bytes are bounded by the controller before insert.
CREATE TABLE media_object (
    id               CHAR(36)     NOT NULL,
    owner_subject_id VARCHAR(64)  NOT NULL,
    content_type     VARCHAR(64)  NOT NULL,
    size_bytes       INT          NOT NULL,
    bytes            MEDIUMBLOB   NOT NULL,
    created_at       TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (id),
    KEY idx_media_owner (owner_subject_id),
    CONSTRAINT chk_media_size CHECK (size_bytes > 0)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
