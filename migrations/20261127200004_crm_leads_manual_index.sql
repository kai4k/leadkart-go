-- G5 review RG2-M14: ?source=manual reads the hand-entered leads through an index of their own.
--
-- A company that buys its leads holds a few manual ones among tens of thousands purchased. The list's
-- source filter was `(source = 'purchased') = (source_purchase_id IS NOT NULL)`, which no index can
-- serve, so a manual page walked the whole company. ListManualCrmLeadsPage carries
-- `source_purchase_id IS NULL` as a literal; this partial index is its keyset walk under custom and
-- generic plans alike.
--
-- Additive; no row is rewritten.

-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_crm_leads_tenant_manual_created
    ON crm.crm_leads (tenant_id, created_at DESC, id DESC)
    WHERE source_purchase_id IS NULL;

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS crm.idx_crm_leads_tenant_manual_created;
