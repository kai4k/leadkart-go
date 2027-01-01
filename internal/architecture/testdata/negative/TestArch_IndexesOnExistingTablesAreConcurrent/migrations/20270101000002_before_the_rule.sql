-- +goose Up
CREATE TABLE app.events (id uuid PRIMARY KEY, at timestamptz);
CREATE INDEX idx_events_old ON app.events (at);
