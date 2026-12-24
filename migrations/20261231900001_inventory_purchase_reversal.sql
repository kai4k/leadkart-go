-- LeadKart Go — PBI-18: cancelling a goods receipt takes its units back out of
-- their batches. That is its own ledger type and its own saga request kind.
-- Only the allowed sets widen; no row changes (ADR 0071).

-- +goose Up
-- +goose StatementBegin
ALTER TABLE inventory.stock_movements DROP CONSTRAINT stock_movements_type_check;
ALTER TABLE inventory.stock_movements
    ADD CONSTRAINT stock_movements_type_check
    CHECK (type IN ('inbound','outbound','adjustment','reservation','release',
                    'quarantine','release_quarantine','write_off','return_to_maker','purchase_reversal'));
ALTER TABLE inventory.stock_requests DROP CONSTRAINT stock_requests_kind_check;
ALTER TABLE inventory.stock_requests ADD CONSTRAINT stock_requests_kind_check
    CHECK (kind IN ('order_shipment','purchase_receipt','maker_return','order_reservation','order_release','purchase_reversal'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- NOT VALID: rows of the new type or kind stay as written (ADR 0071).
ALTER TABLE inventory.stock_movements DROP CONSTRAINT stock_movements_type_check;
ALTER TABLE inventory.stock_movements
    ADD CONSTRAINT stock_movements_type_check
    CHECK (type IN ('inbound','outbound','adjustment','reservation','release',
                    'quarantine','release_quarantine','write_off','return_to_maker')) NOT VALID;
ALTER TABLE inventory.stock_requests DROP CONSTRAINT stock_requests_kind_check;
ALTER TABLE inventory.stock_requests ADD CONSTRAINT stock_requests_kind_check
    CHECK (kind IN ('order_shipment','purchase_receipt','maker_return','order_reservation','order_release')) NOT VALID;
-- +goose StatementEnd
