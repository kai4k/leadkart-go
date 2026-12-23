-- +goose Up
CREATE TABLE app.items (id uuid PRIMARY KEY, name text);
CREATE INDEX items_name_trgm ON app.items USING gin (name gin_trgm_ops);
-- +goose Down
DROP TABLE app.items;
