-- The order's invoice number and e-way value as Dispatch heard them (orders.invoice_issued.v1), recorded once:
-- SELECT and INSERT only. IDEMPOTENT Up: the production checklist's grants repair re-runs it (it carries a REVOKE).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS dispatch.order_invoices (
    tenant_id        uuid   NOT NULL,
    order_id         uuid   NOT NULL,
    invoice_number   text   NOT NULL,
    eway_value_paise bigint NOT NULL CHECK (eway_value_paise >= 0),
    PRIMARY KEY (tenant_id, order_id)
);

COMMENT ON TABLE dispatch.order_invoices IS 'no-author: event-fed read model (orders.invoice_issued.v1)';

ALTER TABLE dispatch.order_invoices ENABLE ROW LEVEL SECURITY;
ALTER TABLE dispatch.order_invoices FORCE ROW LEVEL SECURITY;

-- recorded once, never changed or deleted: no UPDATE or DELETE policy
DROP POLICY IF EXISTS order_invoices_select ON dispatch.order_invoices;
CREATE POLICY order_invoices_select ON dispatch.order_invoices
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS order_invoices_insert ON dispatch.order_invoices;
CREATE POLICY order_invoices_insert ON dispatch.order_invoices
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT ON dispatch.order_invoices TO leadkart_app;
        REVOKE UPDATE, DELETE ON dispatch.order_invoices FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE dispatch.order_invoices;
-- +goose StatementEnd
