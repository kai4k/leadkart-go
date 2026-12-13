-- +goose Up
-- +goose StatementBegin
CREATE TABLE app.a (id uuid PRIMARY KEY);
CREATE TABLE app.b (id uuid PRIMARY KEY, x int NOT NULL);
CREATE TABLE app.c (id uuid NOT NULL, CONSTRAINT c_key PRIMARY KEY (id));
CREATE TABLE app.d (x int NOT NULL);
CREATE TABLE app.e (
    id uuid NOT NULL PRIMARY KEY,
    x  int NOT NULL
);
CREATE TABLE app.f (a int NOT NULL, b int NOT NULL, PRIMARY KEY (a, b));
CREATE TABLE app.g (id uuid PRIMARY KEY);
CREATE TABLE app.h (id uuid);
-- +goose StatementEnd

-- +goose Down
DROP TABLE app.a;
