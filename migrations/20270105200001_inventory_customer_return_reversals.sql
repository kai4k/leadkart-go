-- A reversed credit note (PBI-87a) takes the goods it brought back out again: its own ledger types under its own
-- request kind.

-- The kind and type lists widen; no data is deleted (ADR 0070).
-- +goose Up
ALTER TABLE inventory.stock_movements
    DROP CONSTRAINT stock_movements_type_check,
    ADD CONSTRAINT stock_movements_type_check CHECK (type IN ('inbound','outbound','adjustment','reservation','release',
        'quarantine','release_quarantine','write_off','return_to_maker','purchase_reversal',
        'rebatch_out','rebatch_in','customer_return','customer_return_quarantine','maker_return_reversal',
        'reversal','customer_return_reversal','customer_return_quarantine_reversal'));
ALTER TABLE inventory.stock_requests
    DROP CONSTRAINT stock_requests_kind_check,
    ADD CONSTRAINT stock_requests_kind_check CHECK (kind IN ('order_shipment','purchase_receipt','maker_return',
        'order_reservation','order_release','purchase_reversal','customer_return','maker_return_reversal',
        'customer_return_reversal'));

-- +goose Down
-- NOT VALID: rows of the new types and kind stay as written (ADR 0071).
ALTER TABLE inventory.stock_requests
    DROP CONSTRAINT stock_requests_kind_check,
    ADD CONSTRAINT stock_requests_kind_check CHECK (kind IN ('order_shipment','purchase_receipt','maker_return',
        'order_reservation','order_release','purchase_reversal','customer_return','maker_return_reversal')) NOT VALID;
ALTER TABLE inventory.stock_movements
    DROP CONSTRAINT stock_movements_type_check,
    ADD CONSTRAINT stock_movements_type_check CHECK (type IN ('inbound','outbound','adjustment','reservation','release',
        'quarantine','release_quarantine','write_off','return_to_maker','purchase_reversal',
        'rebatch_out','rebatch_in','customer_return','customer_return_quarantine','maker_return_reversal','reversal')) NOT VALID;
