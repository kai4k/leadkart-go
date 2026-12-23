-- +goose Up
CREATE TABLE app.invoices (
    id uuid PRIMARY KEY,
    net_amount bigint NOT NULL
);
-- +goose Down
DROP TABLE app.invoices;
