-- PBI-20: goods a customer sends back go into their batch, sellable or quarantined, each with its own ledger type and
-- under its own stock request kind. Only the allowed sets widen; no row changes (ADR 0071).

-- +goose Up
-- +goose StatementBegin
ALTER TABLE inventory.stock_movements DROP CONSTRAINT stock_movements_type_check;
ALTER TABLE inventory.stock_movements
    ADD CONSTRAINT stock_movements_type_check
    CHECK (type IN ('inbound','outbound','adjustment','reservation','release',
                    'quarantine','release_quarantine','write_off','return_to_maker','purchase_reversal',
                    'rebatch_out','rebatch_in','customer_return','customer_return_quarantine'));
ALTER TABLE inventory.stock_requests DROP CONSTRAINT stock_requests_kind_check;
ALTER TABLE inventory.stock_requests ADD CONSTRAINT stock_requests_kind_check
    CHECK (kind IN ('order_shipment','purchase_receipt','maker_return','order_reservation','order_release','purchase_reversal',
                    'customer_return'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- NOT VALID: rows of the new types or kind stay as written (ADR 0071).
ALTER TABLE inventory.stock_movements DROP CONSTRAINT stock_movements_type_check;
ALTER TABLE inventory.stock_movements
    ADD CONSTRAINT stock_movements_type_check
    CHECK (type IN ('inbound','outbound','adjustment','reservation','release',
                    'quarantine','release_quarantine','write_off','return_to_maker','purchase_reversal','rebatch_out','rebatch_in')) NOT VALID;
ALTER TABLE inventory.stock_requests DROP CONSTRAINT stock_requests_kind_check;
ALTER TABLE inventory.stock_requests ADD CONSTRAINT stock_requests_kind_check
    CHECK (kind IN ('order_shipment','purchase_receipt','maker_return','order_reservation','order_release','purchase_reversal')) NOT VALID;
-- +goose StatementEnd
