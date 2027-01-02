-- A held bill can be entered again (PBI-93); who did so cannot release it.

-- +goose Up
ALTER TABLE purchase.bills ADD COLUMN revised_by_membership_id uuid;

-- +goose Down
ALTER TABLE purchase.bills DROP COLUMN revised_by_membership_id;
