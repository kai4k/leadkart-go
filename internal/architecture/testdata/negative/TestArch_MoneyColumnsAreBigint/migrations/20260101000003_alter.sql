-- +goose Up
ALTER TABLE app.invoices ADD COLUMN late_fee integer NOT NULL DEFAULT 0;
-- +goose Down
ALTER TABLE app.invoices DROP COLUMN late_fee;
