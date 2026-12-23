-- +goose Up
CREATE TABLE app.items (id uuid PRIMARY KEY, item_code text NOT NULL);
-- +goose Down
DROP TABLE app.items;
