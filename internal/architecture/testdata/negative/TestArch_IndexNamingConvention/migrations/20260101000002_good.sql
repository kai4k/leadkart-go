-- +goose Up
CREATE INDEX idx_widgets_name ON app.widgets (name);
-- +goose Down
DROP INDEX idx_widgets_name;
