-- +goose Up
CREATE INDEX widgets_name ON app.widgets (name);
-- +goose Down
DROP INDEX widgets_name;
