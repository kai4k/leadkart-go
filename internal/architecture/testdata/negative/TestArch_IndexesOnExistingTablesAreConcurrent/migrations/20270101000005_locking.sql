-- +goose Up
CREATE INDEX idx_events_locking ON app.events (at);
DROP INDEX app.idx_events_old;
ALTER TABLE app.events ADD CONSTRAINT events_at_key UNIQUE (at);
-- +goose Down
CREATE INDEX CONCURRENTLY idx_events_in_tx ON app.events (at);
