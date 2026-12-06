-- A checkout's stock holds, one row per line.
--
-- The reservation exists in `inventory_reservation`, but a payment needs to
-- find the holds a checkout took without re-deriving the idempotency key: the
-- key is the buyer's confirm command plus the line id, and a settlement runs
-- from the provider's callback, which never saw that command. This table is
-- the durable link between the two.
--
-- It is written in the confirm's own transaction, so a checkout always has its
-- rows and a failed confirm has none. On payment the holds are committed
-- (reserved → sold); on close they are released (reserved → available). Without
-- this, `order_reserved` only ever grows: every order permanently removes its
-- stock from sale.
CREATE TABLE checkout_reservation (
    checkout_id    BIGINT NOT NULL,
    line_id        BIGINT NOT NULL,
    reservation_id BIGINT NOT NULL,
    PRIMARY KEY (checkout_id, line_id),
    KEY idx_checkout_reservation (reservation_id)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4;
