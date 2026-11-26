-- G5b C3-3: GET /platform/tenants as a keyset page, newest first, optionally of one status.
--
-- The tenants table is not behind row-level security (each row IS a tenant), so the existing trigram
-- index idx_tenants_search_trgm serves the name search, and idx_tenants_created_keyset (migration
-- 20260518000001, created_at DESC, id DESC) serves the unfiltered walk. The status-filtered page needs
-- the status in front of the sort key, or it reads every company to cut one page; the old single-column
-- partial idx_tenants_status (it left suspended companies out) cannot give that order.
--
-- Additive; no row is rewritten.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_tenants_status_created_keyset
    ON identity.tenants (status, created_at DESC, id DESC);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS identity.idx_tenants_status_created_keyset;

-- +goose StatementEnd
