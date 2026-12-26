-- +goose Up
ALTER TABLE app.invoices ALTER COLUMN price TYPE int;
ALTER TABLE app.invoices ALTER cost SET DATA TYPE real;
-- +goose Down
SELECT 1;
