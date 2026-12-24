-- LeadKart Go — inventory.stock_change_requests: a write-off or adjustment waiting for a second person.
--
-- A request moves no stock. Another member approves it (the movement is written in the same
-- transaction and named here) or rejects it, or the requester withdraws it. Never deleted.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE TABLE inventory.stock_change_requests (
    id                          uuid        PRIMARY KEY,
    tenant_id                   uuid        NOT NULL,
    batch_id                    uuid        NOT NULL REFERENCES inventory.batches(id),
    type                        text        NOT NULL CHECK (type IN ('write_off','adjustment')),
    direction                   text        NOT NULL DEFAULT '' CHECK (direction IN ('','up','down')),
    quantity                    bigint      NOT NULL CHECK (quantity > 0),
    reason                      text        NOT NULL CHECK (char_length(reason) BETWEEN 1 AND 500),
    state                       text        NOT NULL CHECK (state IN ('pending','approved','rejected','withdrawn')),
    requested_by_membership_id  uuid        NOT NULL,
    requested_at                timestamptz NOT NULL,
    decided_by_membership_id    uuid        NULL,
    decided_at                  timestamptz NULL,
    decision_reason             text        NOT NULL DEFAULT '' CHECK (char_length(decision_reason) <= 500),
    movement_id                 uuid        NULL,
    CONSTRAINT chk_stock_change_direction CHECK ((type = 'adjustment') = (direction <> '')),
    CONSTRAINT chk_stock_change_decided CHECK ((state = 'pending') = (decided_by_membership_id IS NULL)),
    CONSTRAINT chk_stock_change_movement CHECK ((state = 'approved') = (movement_id IS NOT NULL)),
    -- nobody approves or rejects their own request
    CONSTRAINT chk_stock_change_second_person CHECK (
        state NOT IN ('approved','rejected') OR decided_by_membership_id <> requested_by_membership_id)
);

-- the approval queue, oldest first
CREATE INDEX idx_stock_change_pending ON inventory.stock_change_requests (tenant_id, requested_at, id)
    WHERE state = 'pending';
-- a member's own requests, newest first
CREATE INDEX idx_stock_change_requester ON inventory.stock_change_requests
    (tenant_id, requested_by_membership_id, requested_at DESC, id DESC);
CREATE INDEX idx_stock_change_batch ON inventory.stock_change_requests (tenant_id, batch_id);

ALTER TABLE inventory.stock_change_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE inventory.stock_change_requests FORCE ROW LEVEL SECURITY;

CREATE POLICY stock_change_requests_select ON inventory.stock_change_requests
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY stock_change_requests_insert ON inventory.stock_change_requests
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY stock_change_requests_update ON inventory.stock_change_requests
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE inventory.stock_change_requests IS
    'Write-off and adjustment requests awaiting a second person. Never deleted; tenant-scoped, FORCE RLS.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.stock_change_requests) THEN
        RAISE EXCEPTION 'migration 20261231900001 down: inventory.stock_change_requests holds requests (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP TABLE inventory.stock_change_requests;
-- +goose StatementEnd
