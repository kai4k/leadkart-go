-- PBI-91: a credit note that takes goods back waits for Inventory to receive them. The wait is kept so a return that never
-- got its answer shows as stalled and can be asked again.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE TABLE orders.credit_note_restocks (
    tenant_id      uuid        NOT NULL,
    credit_note_id uuid        NOT NULL,
    requested_at   timestamptz NOT NULL,
    restocked_at   timestamptz NULL,
    PRIMARY KEY (tenant_id, credit_note_id),
    CONSTRAINT fk_orders_credit_note_restocks_note FOREIGN KEY (tenant_id, credit_note_id)
        REFERENCES orders.credit_notes (tenant_id, id)
);

-- the stalled-saga count reads only the waits still open.
CREATE INDEX idx_orders_credit_note_restocks_pending ON orders.credit_note_restocks (requested_at)
    WHERE restocked_at IS NULL;

COMMENT ON TABLE orders.credit_note_restocks IS
    'no-author: written with its credit note, which carries the author, then moved only by Inventory''s answer. Tenant-scoped, FORCE RLS: the goods are asked of Inventory at requested_at and received at restocked_at.';

ALTER TABLE orders.credit_note_restocks ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.credit_note_restocks FORCE  ROW LEVEL SECURITY;

CREATE POLICY orders_credit_note_restocks_select ON orders.credit_note_restocks
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_credit_note_restocks_insert ON orders.credit_note_restocks
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_credit_note_restocks_update ON orders.credit_note_restocks
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP TABLE orders.credit_note_restocks;
-- +goose StatementEnd
