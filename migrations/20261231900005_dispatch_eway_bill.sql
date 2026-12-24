-- E-way bill (roadmap 1.21): the note keeps the bill's particulars, and the order's invoice number and e-way value
-- (orders.invoice_issued.v1). The invoice may reach Dispatch before the note exists, so it is kept by order in
-- dispatch.order_invoices (the next migration) and copied onto the note.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE dispatch.consignment_notes
    ADD COLUMN invoice_number     text,
    ADD COLUMN eway_value_paise   bigint CHECK (eway_value_paise >= 0),
    ADD COLUMN eway_bill_number   text CHECK (eway_bill_number ~ '^[0-9]{12}$'),
    ADD COLUMN eway_bill_date     date,
    ADD COLUMN eway_valid_until   date,
    ADD COLUMN vehicle_number     text CHECK (vehicle_number ~ '^[A-Z0-9]{4,15}$'),
    ADD COLUMN transporter_id     text CHECK (transporter_id ~ '^[0-9A-Z]{15}$'),
    ADD COLUMN transporter_name   text CHECK (length(transporter_name) <= 120),
    ADD COLUMN eway_recorded_at   timestamptz,
    ADD COLUMN eway_recorded_by   uuid,
    ADD CONSTRAINT consignment_notes_eway_bill_whole CHECK (
        num_nulls(eway_bill_number, eway_bill_date, eway_valid_until, eway_recorded_at, eway_recorded_by) IN (0, 5)
        AND (eway_bill_number IS NOT NULL OR num_nonnulls(vehicle_number, transporter_id, transporter_name) = 0)
        AND eway_valid_until >= eway_bill_date);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while an e-way bill is recorded.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM dispatch.consignment_notes WHERE eway_bill_number IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261231900001 down: an e-way bill is recorded (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
ALTER TABLE dispatch.consignment_notes
    DROP CONSTRAINT consignment_notes_eway_bill_whole,
    DROP COLUMN invoice_number,
    DROP COLUMN eway_value_paise,
    DROP COLUMN eway_bill_number,
    DROP COLUMN eway_bill_date,
    DROP COLUMN eway_valid_until,
    DROP COLUMN vehicle_number,
    DROP COLUMN transporter_id,
    DROP COLUMN transporter_name,
    DROP COLUMN eway_recorded_at,
    DROP COLUMN eway_recorded_by;
-- +goose StatementEnd
