-- +goose Up
INSERT INTO app.b (id) SELECT id FROM app.a;
-- +goose Down
SELECT 1;
