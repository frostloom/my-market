-- `returned` is a cumulative movement counter, not a permanently unavailable
-- bucket. A unit released during a live campaign is held again by the next
-- reservation; only `held` and `sold` reduce what the allocation can still sell.
--
-- V15 bounded `returned + held + sold` by quantity. That made the first release
-- permanently shrink the campaign even though the state machine promised it was
-- sellable again. Replace that check with the actual capacity invariant.

ALTER TABLE inventory_allocation
    ADD COLUMN closed TINYINT(1) NOT NULL DEFAULT 0 COMMENT 'campaign remainder already returned',
    DROP CHECK chk_allocation_bounds,
    DROP CHECK chk_allocation_held,
    ADD CONSTRAINT chk_allocation_bounds CHECK (
        quantity > 0 AND returned >= 0
    ),
    ADD CONSTRAINT chk_allocation_held CHECK (
        held >= 0 AND returned >= 0 AND sold >= 0
        AND held + sold <= quantity
    );
