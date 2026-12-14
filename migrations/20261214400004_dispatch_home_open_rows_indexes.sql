-- The Home's dispatch rows walk an index of their own (lane ST).
--
-- Why: beside a long tail of small companies a generic plan prices "tenant_id = $1" as a few rows, so every
-- company-led index looks as cheap as a key and the Home's reads flipped between them with the statistics:
--   - HomeRoadRows (the notes on the road, the earliest expected delivery first) and HomeWaitingRows (the notes
--     waiting to be sent, the oldest first), whole-company reads bounded by the company's live work (its open
--     notes, never its history), read idx_cn_tenant_status_created or idx_cn_tenant_lead_open (every open note
--     of the company) and sorted it. Each now has the partial index of its own statuses in its own order: the
--     read walks the company's road or waiting notes as listed and stops at the row limit.
--   - Their lead-scoped twins read the scope's open notes through idx_cn_tenant_lead_open or the company's
--     open notes filtered by lead, a pick that flipped too, and with the new indexes a generic plan walked the
--     company's road or waiting notes filtered by lead. They now read one lead at a time (a LATERAL with the
--     row limit) through the lead's own partial index of the row's statuses in the listed order
--     (idx_cn_tenant_lead_road, idx_cn_tenant_lead_waiting): each lead's first rows, no sort per lead, which
--     beats a walk of the company's notes filtered by the lead under either plan. Neither predicate holds
--     every open note, so the counts keep idx_cn_tenant_lead_open (a scope) as before. A lead-led index
--     without the company was tried and refused: a whole-company read can scan it whole (every company's
--     waiting notes) inside a BitmapAnd.
--
-- The open notes are about one in a hundred, so the partial indexes stay small. Proven by
-- TestHomeFacts_Statements_UseTheirOwnIndex and TestConsignmentNotesList_UsesItsOwnIndexForEveryScopeUnderCustomAndGenericPlans
-- beside a tail of 5,000 companies. Pre-launch: nothing is backfilled; the indexes are built in the migration's
-- transaction.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_cn_tenant_road_expected
    ON dispatch.consignment_notes (tenant_id, expected_delivery_at NULLS LAST, id)
    WHERE status IN ('dispatched', 'in_transit');

CREATE INDEX idx_cn_tenant_waiting_created
    ON dispatch.consignment_notes (tenant_id, created_at, id)
    WHERE status IN ('pending', 'dispatching', 'dispatch_failed');

CREATE INDEX idx_cn_tenant_lead_road
    ON dispatch.consignment_notes (tenant_id, customer_lead_id, expected_delivery_at NULLS LAST, id)
    WHERE status IN ('dispatched', 'in_transit');

CREATE INDEX idx_cn_tenant_lead_waiting
    ON dispatch.consignment_notes (tenant_id, customer_lead_id, created_at, id)
    WHERE status IN ('pending', 'dispatching', 'dispatch_failed');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX dispatch.idx_cn_tenant_lead_waiting;
DROP INDEX dispatch.idx_cn_tenant_lead_road;

DROP INDEX dispatch.idx_cn_tenant_waiting_created;
DROP INDEX dispatch.idx_cn_tenant_road_expected;
-- +goose StatementEnd
