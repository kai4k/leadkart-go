-- G5 review RG2-I2: a consignment note records its order's customer lead.
--
-- A note follows its order's lead scope (ADR 0076 N-9). The C-3 list of a restricted caller used to read
-- every lead in scope, then every order of those leads (unbounded: it grew with the company's whole
-- order history), and bind all of those order ids into the note list on every page. The note now
-- carries customer_lead_id, set when it is created (Dispatch already resolves an order's lead), so the
-- list binds the scope's lead ids in Dispatch's own statement, like the orders lists do.
--
-- The column is NOT NULL from the start and nothing is backfilled (pre-launch: nothing is live, and a
-- Dispatch migration must not read Orders' table). A development database that already holds
-- consignment notes must be recreated, as BFF 4r says for 100030 to 100038 (BFF 4t).
--
-- No foreign key: customer_lead_id names a CRM lead and order_id an Orders order, and cross-module
-- references are wire-stable uuids, never FKs (ADR 0001; orders.orders.customer_lead_id is the same).
-- The order's lead never changes, so the copy cannot drift.
--
-- Index idx_cn_tenant_lead_created (tenant, customer lead, created_at DESC, id DESC) serves the
-- restricted note list; the Home's lead-scoped reads have a partial index of their own (20261127200005).
--
-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE dispatch.consignment_notes ADD COLUMN customer_lead_id uuid NOT NULL;

CREATE INDEX idx_cn_tenant_lead_created
    ON dispatch.consignment_notes (tenant_id, customer_lead_id, created_at DESC, id DESC);

COMMENT ON COLUMN dispatch.consignment_notes.customer_lead_id IS
    'The customer lead of the note''s order, copied when the note is created (a note follows its order''s lead scope, ADR 0076 N-9). Not an FK (ADR 0001).';

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS dispatch.idx_cn_tenant_lead_created;
ALTER TABLE dispatch.consignment_notes DROP COLUMN IF EXISTS customer_lead_id;
