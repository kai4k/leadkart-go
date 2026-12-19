-- LeadKart Go — cancelling a received goods receipt (plan W1 Task 1).
--
--   * status    — goods_receipts gains cancelling | cancelled. A cancellation is a saga: the packing material
--                 leaves, then Inventory takes the batches' units back out. A refusal returns the receipt to
--                 received with the reason. Nothing is deleted (ADR 0071): a cancelled receipt keeps its
--                 number and lines, and releases its delivery keys so the delivery can be posted again.
--   * cancel_*  — the latest attempt: reason, who, when, the step awaited, whether the material has left, and
--                 the refusal (code, batch, short quantity).
--   * material movements — receipt_reversal takes the received packing material out again;
--                 receipt_reversal_undone puts it back when Inventory refuses the stock.
--
-- The Down refuses while a receipt is cancelling or cancelled, or a reversal movement exists (roll forward).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.goods_receipts
    DROP CONSTRAINT goods_receipts_status_check,
    ADD CONSTRAINT goods_receipts_status_check CHECK (status IN ('pending','received','failed','cancelling','cancelled')),
    ADD COLUMN cancel_reason                     text        NOT NULL DEFAULT '' CHECK (char_length(cancel_reason) <= 500),
    ADD COLUMN cancel_requested_at               timestamptz NULL,
    ADD COLUMN cancel_requested_by_membership_id uuid        NULL,
    ADD COLUMN cancel_attempt_id                 uuid        NULL,
    ADD COLUMN cancel_step                       text        NULL CHECK (cancel_step IN ('materials','stock')),
    ADD COLUMN cancel_materials_out              boolean     NOT NULL DEFAULT false,
    ADD COLUMN cancel_failure_code               varchar(100) NOT NULL DEFAULT '',
    ADD COLUMN cancel_failure_batch_id           uuid        NULL,
    ADD COLUMN cancel_failure_batch_number       varchar(100) NOT NULL DEFAULT '',
    ADD COLUMN cancel_failure_short_qty          bigint      NOT NULL DEFAULT 0 CHECK (cancel_failure_short_qty >= 0),
    ADD COLUMN cancelled_at                      timestamptz NULL,
    ADD CONSTRAINT chk_purchase_grn_cancelled_at_follows_status CHECK ((status = 'cancelled') = (cancelled_at IS NOT NULL)),
    ADD CONSTRAINT chk_purchase_grn_cancelling_has_attempt
        CHECK (status <> 'cancelling' OR (cancel_attempt_id IS NOT NULL AND cancel_step IS NOT NULL AND cancel_reason <> ''));

ALTER TABLE purchase.material_movements
    DROP CONSTRAINT material_movements_kind_check,
    ADD CONSTRAINT material_movements_kind_check
        CHECK (kind IN ('receipt','job_work_out','job_work_in','adjustment','receipt_reversal','receipt_reversal_undone'));

COMMENT ON COLUMN purchase.goods_receipts.status IS
    'pending (Inventory has not answered) | received | failed | cancelling (a step has not answered) | cancelled.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.goods_receipts WHERE status IN ('cancelling','cancelled'))
       OR EXISTS (SELECT 1 FROM purchase.material_movements WHERE kind IN ('receipt_reversal','receipt_reversal_undone')) THEN
        RAISE EXCEPTION 'migration 20261230100000 down: a goods receipt was cancelled (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.material_movements
    DROP CONSTRAINT material_movements_kind_check,
    ADD CONSTRAINT material_movements_kind_check CHECK (kind IN ('receipt','job_work_out','job_work_in','adjustment'));

ALTER TABLE purchase.goods_receipts
    DROP CONSTRAINT chk_purchase_grn_cancelling_has_attempt,
    DROP CONSTRAINT chk_purchase_grn_cancelled_at_follows_status,
    DROP COLUMN cancelled_at, DROP COLUMN cancel_failure_short_qty, DROP COLUMN cancel_failure_batch_number,
    DROP COLUMN cancel_failure_batch_id, DROP COLUMN cancel_failure_code, DROP COLUMN cancel_materials_out,
    DROP COLUMN cancel_step, DROP COLUMN cancel_attempt_id, DROP COLUMN cancel_requested_by_membership_id,
    DROP COLUMN cancel_requested_at, DROP COLUMN cancel_reason,
    DROP CONSTRAINT goods_receipts_status_check,
    ADD CONSTRAINT goods_receipts_status_check CHECK (status IN ('pending','received','failed'));
-- +goose StatementEnd
