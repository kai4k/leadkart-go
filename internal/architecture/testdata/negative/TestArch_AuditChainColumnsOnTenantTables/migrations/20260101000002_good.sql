-- +goose Up
CREATE TABLE app.gadgets (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL,
    created_by_membership_id uuid
);
-- +goose Down
DROP TABLE app.gadgets;
