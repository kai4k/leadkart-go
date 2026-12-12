-- LeadKart Go — inventory.stock_requests: Inventory's decision ledger of the saga requests (design X4E §1, §8).
--
-- Dispatch, goods receipt and debit-note return are sagas: Orders and Purchase ask Inventory to move stock
-- by event, and Inventory answers by event. Inventory decides each request ONCE, in the same transaction as
-- its effect and its reply, and records it here, keyed by the request id (a dispatch attempt id, a goods
-- receipt id, a debit note id). A request already in the ledger is answered again with the reply it got
-- (`answer`, the reply event as sent) and changes nothing, so a redelivery, a replayed dead letter and a
-- late stale request can never act twice or act differently (the imports.import_chunks precedent).
--
--   * kind     — order_shipment | purchase_receipt | maker_return.
--   * outcome  — done (the stock moved) | refused (nothing moved; reason says why).
--   * reason   — empty when done; else a code of the kind's closed list (the domain holds the list).
--   * created_by_membership_id — the member the request ran for (the movement rows carry the same membership).
--
-- Append-only: a decision is never changed or deleted (no UPDATE or DELETE policy or grant). Pre-launch: a
-- new table, no backfill.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE TABLE inventory.stock_requests (
    id         uuid        PRIMARY KEY,
    tenant_id  uuid        NOT NULL REFERENCES identity.tenants(id),
    kind       text        NOT NULL CHECK (kind IN ('order_shipment','purchase_receipt','maker_return')),
    -- what the request is about: the order id, the receipt id, the debit note id
    source_id  text        NOT NULL CHECK (char_length(source_id) BETWEEN 1 AND 200),
    outcome    text        NOT NULL CHECK (outcome IN ('done','refused')),
    reason     text        NOT NULL DEFAULT '' CHECK (char_length(reason) <= 100),
    -- the reply event as it was sent, so an answer repeated later is the same
    answer     jsonb       NOT NULL CHECK (jsonb_typeof(answer) = 'object'),
    created_by_membership_id uuid  NOT NULL,
    decided_at timestamptz NOT NULL,
    CONSTRAINT chk_stock_requests_reason_follows_outcome CHECK ((outcome = 'refused') = (reason <> ''))
);

-- the requests of one source (an order's attempts, a receipt's)
CREATE INDEX idx_stock_requests_tenant_source ON inventory.stock_requests (tenant_id, source_id);

ALTER TABLE inventory.stock_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE inventory.stock_requests FORCE ROW LEVEL SECURITY;

CREATE POLICY stock_requests_select ON inventory.stock_requests
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY stock_requests_insert ON inventory.stock_requests
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE inventory.stock_requests IS
    'Inventory decision ledger of the saga requests (design X4E): one row per request id, decided once with its effect and reply; answered again from here. Append-only, tenant-scoped, FORCE RLS.';

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT ON inventory.stock_requests TO leadkart_app;
        REVOKE UPDATE, DELETE ON inventory.stock_requests FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Dropping the ledger forgets which requests were decided: a redelivered request would then be decided again.
-- The Down refuses while a decision exists (roll forward instead). is_platform lets the check see every
-- company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.stock_requests) THEN
        RAISE EXCEPTION 'migration 20261212090003 down: inventory.stock_requests holds decisions (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP TABLE inventory.stock_requests;
-- +goose StatementEnd
