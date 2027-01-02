-- A held bill can be entered again (PBI-93); nobody who did so can release it.

-- +goose Up
ALTER TABLE purchase.bills ADD COLUMN revised_by_membership_ids uuid[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE purchase.bills DROP COLUMN revised_by_membership_ids;
