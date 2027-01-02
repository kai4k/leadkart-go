-- PBI-87a: a payment is reversed once; a bank reference and a cheque line stay unique within a correction round. Each
-- new index is built before the one it replaces is dropped.

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_payments_reverses;
CREATE UNIQUE INDEX CONCURRENTLY uq_orders_payments_reverses
    ON orders.payments (tenant_id, reverses_payment_id) WHERE reverses_payment_id IS NOT NULL;
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_payments_reference_round;
CREATE UNIQUE INDEX CONCURRENTLY uq_orders_payments_reference_round
    ON orders.payments (tenant_id, external_reference, correction_round) WHERE external_reference <> '';
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_payments_cheque_line_round;
CREATE UNIQUE INDEX CONCURRENTLY uq_orders_payments_cheque_line_round
    ON orders.payments (tenant_id, cheque_id, order_id, kind, cheque_presentation, correction_round) WHERE cheque_id IS NOT NULL;
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_payments_external_reference;
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_payments_cheque_order;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_payments_external_reference;
CREATE UNIQUE INDEX CONCURRENTLY uq_orders_payments_external_reference
    ON orders.payments (tenant_id, external_reference) WHERE external_reference <> '';
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_payments_cheque_order;
CREATE UNIQUE INDEX CONCURRENTLY uq_orders_payments_cheque_order
    ON orders.payments (tenant_id, cheque_id, order_id, kind, cheque_presentation) WHERE cheque_id IS NOT NULL;
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_payments_cheque_line_round;
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_payments_reference_round;
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_payments_reverses;
