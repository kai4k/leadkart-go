-- +goose Up
CREATE TABLE app.widgets (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL
);
-- +goose Down
DROP TABLE app.widgets;
