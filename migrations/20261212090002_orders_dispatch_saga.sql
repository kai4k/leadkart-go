-- LeadKart Go — the Orders participant of the dispatch saga (design X4E §2, §8, Task X4E-3).
--
-- 1. orders.orders.state gains `dispatching`: an invoiced order locked for a dispatch attempt (cancel is
--    refused while it holds). Its compensation, dispatching to invoiced, and its completion, dispatching
--    to dispatched, are domain edges; the CHECK only widens the closed list.
-- 2. orders.dispatch_requests is Orders' decision ledger, one row per dispatch attempt (the attempt id
--    Dispatch minted). The row is written in the same transaction as the order's change and the reply, so a
--    request delivered again is answered from the ledger and a stale one is never accepted late. A row is
--    never deleted (ADR 0071): started becomes dispatched or refused once.
--
-- Pre-launch: no backfill. The Down refuses while the ledger holds a row or an order is dispatching (roll
-- forward instead).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.orders DROP CONSTRAINT orders_state_check;
ALTER TABLE orders.orders ADD CONSTRAINT orders_state_check CHECK (state IN (
    'quotation_draft','quotation_approved','token_paid','confirmed',
    'packed','invoiced','dispatching','dispatched','delivered','complete','cancelled'));

CREATE TABLE orders.dispatch_requests (
    tenant_id           uuid        NOT NULL,
    -- the dispatch attempt id (Dispatch mints one per accepted POST .../dispatch)
    id                  uuid        NOT NULL,
    order_id            uuid        NOT NULL,
    consignment_note_id uuid        NOT NULL,
    status              text        NOT NULL CHECK (status IN ('started', 'dispatched', 'refused')),
    -- the refusal code; empty unless refused
    reason              text        NOT NULL DEFAULT '' CHECK (char_length(reason) <= 200),
    -- the confirmed items sent to Inventory, summed per product: [{product_id, quantity}]
    items               jsonb       NOT NULL DEFAULT '[]'::jsonb,
    -- the member who pressed Dispatch (the actor of the order transitions the attempt causes)
    created_by_membership_id uuid        NOT NULL,
    decided_at          timestamptz NULL,
    updated_at          timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT chk_orders_dispatch_requests_decision CHECK (
        (status = 'started' AND decided_at IS NULL AND reason = '')
        OR (status = 'dispatched' AND decided_at IS NOT NULL AND reason = '')
        OR (status = 'refused' AND decided_at IS NOT NULL AND reason <> ''))
);

CREATE INDEX idx_orders_dispatch_requests_order
    ON orders.dispatch_requests (tenant_id, order_id);

ALTER TABLE orders.dispatch_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.dispatch_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY orders_dispatch_requests_select ON orders.dispatch_requests FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_dispatch_requests_insert ON orders.dispatch_requests FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_dispatch_requests_update ON orders.dispatch_requests FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.dispatch_requests IS 'Orders'' decision ledger of the dispatch saga: one row per dispatch attempt, started then dispatched or refused; a request delivered again is answered from it (design X4E §2).';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the checks see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.dispatch_requests) THEN
        RAISE EXCEPTION 'migration 20261212090002 down: orders.dispatch_requests holds rows (roll forward instead)';
    END IF;
    IF EXISTS (SELECT 1 FROM orders.orders WHERE state = 'dispatching') THEN
        RAISE EXCEPTION 'migration 20261212090002 down: an order is dispatching (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP TABLE orders.dispatch_requests;

ALTER TABLE orders.orders DROP CONSTRAINT orders_state_check;
ALTER TABLE orders.orders ADD CONSTRAINT orders_state_check CHECK (state IN (
    'quotation_draft','quotation_approved','token_paid','confirmed',
    'packed','invoiced','dispatched','delivered','complete','cancelled'));
-- +goose StatementEnd
