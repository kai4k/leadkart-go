-- +goose Up
CREATE TABLE other.queue (id uuid PRIMARY KEY);
-- +goose Down
DROP TABLE other.queue;
