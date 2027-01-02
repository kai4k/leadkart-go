-- An issued debit note entered wrongly is cancelled, never deleted (PBI-87b): the note keeps who, when and why,
-- and the units it returned come back into stock as their own ledger type under their own request kind.
--
-- Roll forward once a note is cancelled: the Down drops who and why.

-- The kind, type and status lists widen; no data is deleted (ADR 0070).
-- +goose Up
ALTER TABLE inventory.stock_movements
    DROP CONSTRAINT stock_movements_type_check,
    ADD CONSTRAINT stock_movements_type_check CHECK (type IN ('inbound','outbound','adjustment','reservation','release',
        'quarantine','release_quarantine','write_off','return_to_maker','purchase_reversal',
        'rebatch_out','rebatch_in','customer_return','customer_return_quarantine','maker_return_reversal'));
ALTER TABLE inventory.stock_requests
    DROP CONSTRAINT stock_requests_kind_check,
    ADD CONSTRAINT stock_requests_kind_check CHECK (kind IN ('order_shipment','purchase_receipt','maker_return',
        'order_reservation','order_release','purchase_reversal','customer_return','maker_return_reversal'));

ALTER TABLE purchase.debit_notes
    DROP CONSTRAINT debit_notes_status_check,
    ADD CONSTRAINT debit_notes_status_check CHECK (status IN ('pending','issued','failed','cancelled')),
    ADD COLUMN cancelled_at               timestamptz NULL,
    ADD COLUMN cancel_reason              text        NOT NULL DEFAULT '' CHECK (char_length(cancel_reason) <= 500),
    ADD COLUMN cancelled_by_membership_id uuid        NULL,
    ADD CONSTRAINT chk_purchase_dn_cancelled_follows_status
        CHECK ((status = 'cancelled') = (cancelled_at IS NOT NULL) AND (cancelled_at IS NULL) = (cancelled_by_membership_id IS NULL));

-- +goose Down
-- NOT VALID: rows of the new types, kind or status stay as written (ADR 0071).
ALTER TABLE purchase.debit_notes
    DROP CONSTRAINT chk_purchase_dn_cancelled_follows_status,
    DROP CONSTRAINT debit_notes_status_check,
    ADD CONSTRAINT debit_notes_status_check CHECK (status IN ('pending','issued','failed')) NOT VALID,
    DROP COLUMN cancelled_at,
    DROP COLUMN cancel_reason,
    DROP COLUMN cancelled_by_membership_id;
ALTER TABLE inventory.stock_requests
    DROP CONSTRAINT stock_requests_kind_check,
    ADD CONSTRAINT stock_requests_kind_check CHECK (kind IN ('order_shipment','purchase_receipt','maker_return',
        'order_reservation','order_release','purchase_reversal','customer_return')) NOT VALID;
ALTER TABLE inventory.stock_movements
    DROP CONSTRAINT stock_movements_type_check,
    ADD CONSTRAINT stock_movements_type_check CHECK (type IN ('inbound','outbound','adjustment','reservation','release',
        'quarantine','release_quarantine','write_off','return_to_maker','purchase_reversal',
        'rebatch_out','rebatch_in','customer_return','customer_return_quarantine')) NOT VALID;
