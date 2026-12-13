-- +goose Up
-- +goose StatementBegin
ALTER TABLE app.a DROP CONSTRAINT a_pkey;
ALTER TABLE app.b DROP CONSTRAINT b_pkey, ADD PRIMARY KEY (id, x);
ALTER TABLE app.c DROP CONSTRAINT IF EXISTS c_key;
ALTER TABLE app.c ADD CONSTRAINT c_key2 PRIMARY KEY (id);
ALTER TABLE app.e DROP COLUMN id;
ALTER TABLE app.f DROP CONSTRAINT f_unrelated_check;
DROP TABLE app.g;
ALTER TABLE app.h ADD PRIMARY KEY (id);
-- +goose StatementEnd

-- +goose Down
ALTER TABLE app.a ADD PRIMARY KEY (id);
