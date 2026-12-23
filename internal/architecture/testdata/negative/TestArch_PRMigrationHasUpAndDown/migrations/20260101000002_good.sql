-- +goose Up
CREATE TABLE tasks.b (id int);
-- +goose Down
DROP TABLE tasks.b;
