-- +goose Up
ALTER TABLE IF EXISTS ONLY app.b
    ADD CONSTRAINT fk_b_x FOREIGN KEY (x)
    REFERENCES Other.T (id);
-- +goose Down
ALTER TABLE app.b DROP CONSTRAINT fk_b_x;
