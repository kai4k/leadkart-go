-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- The note list by dispatched or expected delivery, company wide: the notes with the date in its order, then the
-- notes without it by id.
CREATE INDEX idx_dispatch_consignment_notes_tenant_dispatched
    ON dispatch.consignment_notes (tenant_id, dispatched_at DESC, id DESC)
    WHERE dispatched_at IS NOT NULL;

CREATE INDEX idx_dispatch_consignment_notes_tenant_not_dispatched
    ON dispatch.consignment_notes (tenant_id, id)
    WHERE dispatched_at IS NULL;

CREATE INDEX idx_dispatch_consignment_notes_tenant_expected
    ON dispatch.consignment_notes (tenant_id, expected_delivery_at, id)
    WHERE expected_delivery_at IS NOT NULL;

CREATE INDEX idx_dispatch_consignment_notes_tenant_no_expected
    ON dispatch.consignment_notes (tenant_id, id)
    WHERE expected_delivery_at IS NULL;

-- The same orders inside one lead (own and team scope): one index per sort, the missing date last.
CREATE INDEX idx_dispatch_consignment_notes_tenant_lead_dispatched
    ON dispatch.consignment_notes (tenant_id, customer_lead_id, (COALESCE(dispatched_at, '-infinity'::timestamptz)) DESC, id DESC);

CREATE INDEX idx_dispatch_consignment_notes_tenant_lead_expected
    ON dispatch.consignment_notes (tenant_id, customer_lead_id, (COALESCE(expected_delivery_at, 'infinity'::timestamptz)), id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX dispatch.idx_dispatch_consignment_notes_tenant_lead_expected;
DROP INDEX dispatch.idx_dispatch_consignment_notes_tenant_lead_dispatched;
DROP INDEX dispatch.idx_dispatch_consignment_notes_tenant_no_expected;
DROP INDEX dispatch.idx_dispatch_consignment_notes_tenant_expected;
DROP INDEX dispatch.idx_dispatch_consignment_notes_tenant_not_dispatched;
DROP INDEX dispatch.idx_dispatch_consignment_notes_tenant_dispatched;
-- +goose StatementEnd
