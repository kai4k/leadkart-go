-- +goose Up
INSERT INTO app.b (id) SELECT id FROM app.a;
-- +goose Down
UPDATE app.b SET id = id;
