-- +goose Up
ALTER TABLE app.e DROP CONSTRAINT IF EXISTS e_x_fkey;
-- +goose Down
ALTER TABLE app.e ADD CONSTRAINT e_x_fkey FOREIGN KEY (x) REFERENCES other.t(id);
