-- +goose Up
-- +goose StatementBegin
CREATE TABLE app.i (id uuid PRIMARY KEY);
ALTER TABLE app.i RENAME TO j;
ALTER TABLE app.j DROP CONSTRAINT i_pkey;
CREATE TABLE app.k (id uuid PRIMARY KEY);
ALTER TABLE app.k RENAME CONSTRAINT k_pkey TO k_id;
ALTER TABLE app.k DROP CONSTRAINT k_id;
CREATE TABLE app.l (id uuid PRIMARY KEY);
ALTER TABLE app.l RENAME COLUMN id TO lid;
ALTER TABLE app.l DROP COLUMN lid;
CREATE TABLE app.m (id uuid PRIMARY KEY);
ALTER TABLE app.m RENAME TO n;
ALTER TABLE app.n RENAME COLUMN id TO nid;
ALTER TABLE app.n ADD COLUMN id int;
ALTER TABLE app.n DROP COLUMN id;
ALTER TABLE app.n DROP CONSTRAINT IF EXISTS n_pkey;
-- +goose StatementEnd

-- +goose Down
CREATE TABLE app.x (id uuid);
CREATE TABLE app.y (id uuid PRIMARY KEY);
DROP TABLE app.n;
DROP TABLE app.l;
DROP TABLE app.k;
DROP TABLE app.j;
