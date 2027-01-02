-- PBI-87a: a credit note is reversed once.

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_credit_notes_reverses;
CREATE UNIQUE INDEX CONCURRENTLY uq_orders_credit_notes_reverses
    ON orders.credit_notes (tenant_id, reverses_credit_note_id) WHERE reverses_credit_note_id IS NOT NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_credit_notes_reverses;
