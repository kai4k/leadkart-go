-- Sales rules W1: Orders' copy of the batches Inventory holds for an order, from inventory.order_stock_reserved.v1.
-- A later reservation of the same order supersedes the earlier rows; no row is ever deleted.
-- Re-runnable: the production checklist's privilege repair runs this Up again.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE IF NOT EXISTS orders.order_batch_allocations (
    tenant_id              uuid        NOT NULL,
    reservation_request_id uuid        NOT NULL,
    order_id               uuid        NOT NULL,
    product_id             uuid        NOT NULL,
    batch_id               uuid        NOT NULL,
    quantity               bigint      NOT NULL CHECK (quantity > 0),
    batch_number           text        NOT NULL,
    -- the printed expiry, YYYY-MM
    expiry_month           text        NOT NULL CHECK (expiry_month ~ '^[0-9]{4}-(0[1-9]|1[0-2])$'),
    manufactured_on        date        NULL,
    mrp_paise              bigint      NOT NULL CHECK (mrp_paise >= 0),
    reserved_at            timestamptz NOT NULL,
    -- the member whose action asked for this reservation
    created_by_membership_id uuid      NOT NULL,
    superseded_at          timestamptz NULL,
    PRIMARY KEY (tenant_id, reservation_request_id, batch_id),
    FOREIGN KEY (tenant_id, order_id) REFERENCES orders.orders (tenant_id, id)
);

-- An order's current allocations.
CREATE INDEX IF NOT EXISTS idx_orders_batch_allocations_current
    ON orders.order_batch_allocations (tenant_id, order_id) WHERE superseded_at IS NULL;

ALTER TABLE orders.order_batch_allocations ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.order_batch_allocations FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS orders_order_batch_allocations_select ON orders.order_batch_allocations;
CREATE POLICY orders_order_batch_allocations_select ON orders.order_batch_allocations FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS orders_order_batch_allocations_insert ON orders.order_batch_allocations;
CREATE POLICY orders_order_batch_allocations_insert ON orders.order_batch_allocations FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS orders_order_batch_allocations_update ON orders.order_batch_allocations;
CREATE POLICY orders_order_batch_allocations_update ON orders.order_batch_allocations FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.order_batch_allocations IS
    'The batches Inventory holds for an order, one row per batch of a reservation request. A later reservation supersedes the earlier rows; never deleted.';

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE ON orders.order_batch_allocations TO leadkart_app;
        REVOKE DELETE ON orders.order_batch_allocations FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a row exists. is_platform lets the check see
-- every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.order_batch_allocations) THEN
        RAISE EXCEPTION 'migration 20261229030003 down: batch allocations exist (roll forward instead)';
    END IF;
END
$guard$;

DROP TABLE orders.order_batch_allocations;
-- +goose StatementEnd
