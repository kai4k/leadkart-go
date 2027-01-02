-- PBI-87a: a wrong write-off is taken back by a second row that names it. Neither row is edited, and a write-off is
-- reversed once (the unique index of the next migration).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.write_offs
    ADD COLUMN reverses_id uuid NULL,
    ADD CONSTRAINT fk_orders_write_offs_reverses FOREIGN KEY (tenant_id, reverses_id)
        REFERENCES orders.write_offs (tenant_id, id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders.write_offs DROP COLUMN reverses_id;
-- +goose StatementEnd
