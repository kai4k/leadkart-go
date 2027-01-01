-- +goose NO TRANSACTION
-- +goose Up
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_events_kept ON app.events (at);
DROP INDEX CONCURRENTLY app.idx_events_ok;
ALTER TABLE app.events ADD COLUMN x int;
