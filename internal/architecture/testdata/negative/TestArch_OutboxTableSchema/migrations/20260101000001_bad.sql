-- +goose Up
CREATE TABLE tasks.outbox (id uuid PRIMARY KEY);
CREATE TABLE common.outbox (offset bigint PRIMARY KEY);
-- +goose Down
DROP TABLE common.outbox;
DROP TABLE tasks.outbox;
