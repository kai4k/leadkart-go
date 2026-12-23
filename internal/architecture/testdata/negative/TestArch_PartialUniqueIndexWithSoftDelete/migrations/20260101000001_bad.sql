-- +goose Up
CREATE TABLE app.items (id uuid PRIMARY KEY, code text, is_deleted boolean NOT NULL DEFAULT false);
CREATE UNIQUE INDEX items_code_uq ON app.items (code);
-- +goose Down
DROP TABLE app.items;
