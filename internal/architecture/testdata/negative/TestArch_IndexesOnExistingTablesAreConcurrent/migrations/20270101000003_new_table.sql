-- +goose Up
CREATE TABLE app.notes (id uuid PRIMARY KEY, body text);
CREATE INDEX idx_notes_body ON app.notes (body);
CREATE INDEX idx_events_parent ON ONLY app.events (at);
-- +goose Down
DROP INDEX app.idx_notes_body;
DROP TABLE app.notes;
