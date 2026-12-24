-- LeadKart Go — inventory.stock_counts and its lines: a physical stock count.
--
-- A count lists every batch with stock when it starts. A line holds what was found and what the books
-- held when it was entered; another member posts the differences as adjustments. Never deleted.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE TABLE inventory.stock_counts (
    id                          uuid        PRIMARY KEY,
    tenant_id                   uuid        NOT NULL,
    state                       text        NOT NULL CHECK (state IN ('open','submitted','posted','cancelled')),
    started_by_membership_id    uuid        NOT NULL,
    started_at                  timestamptz NOT NULL,
    submitted_by_membership_id  uuid        NULL,
    submitted_at                timestamptz NULL,
    posted_by_membership_id     uuid        NULL,
    posted_at                   timestamptz NULL,
    cancelled_by_membership_id  uuid        NULL,
    cancelled_at                timestamptz NULL,
    return_reason               text        NOT NULL DEFAULT '' CHECK (char_length(return_reason) <= 500),
    CONSTRAINT chk_stock_count_submitted CHECK (
        state = 'cancelled' OR (state = 'open') = (submitted_by_membership_id IS NULL)),
    CONSTRAINT chk_stock_count_posted CHECK ((state = 'posted') = (posted_by_membership_id IS NOT NULL)),
    CONSTRAINT chk_stock_count_cancelled CHECK ((state = 'cancelled') = (cancelled_by_membership_id IS NOT NULL)),
    -- nobody posts the count they submitted
    CONSTRAINT chk_stock_count_second_person CHECK (
        state <> 'posted' OR posted_by_membership_id <> submitted_by_membership_id)
);

-- one count at a time: two over the same batches would post the same difference twice
CREATE UNIQUE INDEX uq_stock_count_in_progress ON inventory.stock_counts (tenant_id)
    WHERE state IN ('open','submitted');
-- the list, newest first
CREATE INDEX idx_stock_count_started ON inventory.stock_counts (tenant_id, started_at DESC, id DESC);

CREATE TABLE inventory.stock_count_lines (
    count_id    uuid    NOT NULL REFERENCES inventory.stock_counts(id),
    batch_id    uuid    NOT NULL REFERENCES inventory.batches(id),
    tenant_id   uuid    NOT NULL,
    system_qty  bigint  NULL,
    counted_qty bigint  NULL CHECK (counted_qty >= 0),
    counted_by_membership_id uuid NULL,
    PRIMARY KEY (count_id, batch_id),
    CONSTRAINT chk_stock_count_line_tally CHECK (
        (system_qty IS NULL) = (counted_qty IS NULL) AND (counted_qty IS NULL) = (counted_by_membership_id IS NULL))
);

CREATE INDEX idx_stock_count_line_batch ON inventory.stock_count_lines (tenant_id, batch_id);

ALTER TABLE inventory.stock_counts ENABLE ROW LEVEL SECURITY;
ALTER TABLE inventory.stock_counts FORCE ROW LEVEL SECURITY;
ALTER TABLE inventory.stock_count_lines ENABLE ROW LEVEL SECURITY;
ALTER TABLE inventory.stock_count_lines FORCE ROW LEVEL SECURITY;

CREATE POLICY stock_counts_select ON inventory.stock_counts
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY stock_counts_insert ON inventory.stock_counts
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY stock_counts_update ON inventory.stock_counts
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY stock_count_lines_select ON inventory.stock_count_lines
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY stock_count_lines_insert ON inventory.stock_count_lines
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY stock_count_lines_update ON inventory.stock_count_lines
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE inventory.stock_counts IS
    'Physical stock counts. Never deleted; tenant-scoped, FORCE RLS.';
COMMENT ON TABLE inventory.stock_count_lines IS
    'One batch of a stock count: what was found and what the books held then. Tenant-scoped, FORCE RLS.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.stock_counts) THEN
        RAISE EXCEPTION 'migration 20261231900010 down: inventory.stock_counts holds counts (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP TABLE inventory.stock_count_lines;
DROP TABLE inventory.stock_counts;
-- +goose StatementEnd
