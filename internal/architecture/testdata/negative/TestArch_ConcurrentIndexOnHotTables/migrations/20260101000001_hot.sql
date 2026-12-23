-- +goose Up
-- arch-test:hot-table
CREATE TABLE app.events (id uuid PRIMARY KEY);
CREATE INDEX idx_events_id ON app.events (id);
CREATE INDEX CONCURRENTLY idx_events_ok ON app.events (id);
-- +goose Down
DROP TABLE app.events;
