-- G5b C-3: the list of consignment notes, newest first, optionally of one status.
--
-- The unfiltered page walks idx_cn_tenant_created_keyset. The status-filtered page needs the status in
-- front of the sort key, or it reads every note of the company to cut one page; idx_cn_tenant_status
-- (tenant, status) cannot give that order, and the new index serves every lookup it served.
--
-- Additive plus one superseded index dropped; no row is rewritten.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_cn_tenant_status_created
    ON dispatch.consignment_notes (tenant_id, status, created_at DESC, id DESC);
DROP INDEX IF EXISTS dispatch.idx_cn_tenant_status;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

CREATE INDEX idx_cn_tenant_status ON dispatch.consignment_notes (tenant_id, status);
DROP INDEX IF EXISTS dispatch.idx_cn_tenant_status_created;

-- +goose StatementEnd
