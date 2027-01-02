-- A job-work challan or receipt entered wrongly is cancelled, never deleted (PBI-87b). A challan keeps who,
-- when and why in columns; a receipt keeps them in its entry of receipts. The material that moved is moved
-- back by the two undo kinds.
--
-- The Down refuses while a challan is cancelled or an undo movement exists (roll forward).

-- The kind and state lists widen; no data is deleted (ADR 0070).
-- +goose Up
ALTER TABLE purchase.jobwork_challans
    DROP CONSTRAINT jobwork_challans_state_check,
    ADD CONSTRAINT jobwork_challans_state_check CHECK (state IN ('open','closed','cancelled')),
    ADD COLUMN cancelled_at               timestamptz NULL,
    ADD COLUMN cancel_reason              text        NOT NULL DEFAULT '' CHECK (char_length(cancel_reason) <= 500),
    ADD COLUMN cancelled_by_membership_id uuid        NULL,
    ADD CONSTRAINT chk_purchase_jw_cancelled_follows_state
        CHECK ((state = 'cancelled') = (cancelled_at IS NOT NULL) AND (cancelled_at IS NULL) = (cancelled_by_membership_id IS NULL));

ALTER TABLE purchase.material_movements
    DROP CONSTRAINT material_movements_kind_check,
    ADD CONSTRAINT material_movements_kind_check CHECK (kind IN ('receipt','job_work_out','job_work_in','adjustment',
        'receipt_reversal','receipt_reversal_undone','job_work_out_undone','job_work_in_undone'));

-- +goose Down
ALTER TABLE purchase.material_movements
    DROP CONSTRAINT material_movements_kind_check,
    ADD CONSTRAINT material_movements_kind_check CHECK (kind IN ('receipt','job_work_out','job_work_in','adjustment',
        'receipt_reversal','receipt_reversal_undone'));

ALTER TABLE purchase.jobwork_challans
    DROP CONSTRAINT chk_purchase_jw_cancelled_follows_state,
    DROP CONSTRAINT jobwork_challans_state_check,
    ADD CONSTRAINT jobwork_challans_state_check CHECK (state IN ('open','closed')),
    DROP COLUMN cancelled_at,
    DROP COLUMN cancel_reason,
    DROP COLUMN cancelled_by_membership_id;
