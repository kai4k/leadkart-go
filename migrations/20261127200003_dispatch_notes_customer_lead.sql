-- G5 review RG2-I2: a consignment note records its order's customer lead.
--
-- A note follows its order's lead scope (ADR 0076 N-9). The C-3 list of a restricted caller used to read
-- every lead in scope, then every order of those leads (unbounded: it grew with the company's whole
-- order history), and bind all of those order ids into the note list on every page. The note now
-- carries customer_lead_id, set when it is created (Dispatch already resolves an order's lead), so the
-- list binds the scope's lead ids in Dispatch's own statement, like the orders lists do.
--
-- The column is filled from the order of each existing note in this migration, so every database stays
-- valid, and is then NOT NULL: the CHECK is added NOT VALID and validated by its own statement, so SET
-- NOT NULL reuses it instead of scanning again, and the CHECK is dropped. A note whose order does not
-- exist fails the migration loudly (pre-launch: there is no such note).
--
-- No foreign key: customer_lead_id names a CRM lead and order_id an Orders order, and cross-module
-- references are wire-stable uuids, never FKs (ADR 0001; orders.orders.customer_lead_id is the same).
-- The order's lead never changes, so the copy cannot drift.
--
-- Index idx_cn_tenant_lead_created (tenant, customer lead, created_at DESC, id DESC) serves the
-- restricted note list and any other lead-scoped note read (the Home dispatch widgets).
--
-- Both tables are FORCE row-level security, so the transaction sets app.is_platform for the fill.

-- +goose Up
SET LOCAL lock_timeout = '5s';
SELECT set_config('app.is_platform', 'true', true);

ALTER TABLE dispatch.consignment_notes ADD COLUMN customer_lead_id uuid;

UPDATE dispatch.consignment_notes n
SET    customer_lead_id = o.customer_lead_id
FROM   orders.orders o
WHERE  o.tenant_id = n.tenant_id
  AND  o.id = n.order_id;

ALTER TABLE dispatch.consignment_notes
    ADD CONSTRAINT chk_cn_customer_lead_present CHECK (customer_lead_id IS NOT NULL) NOT VALID;
ALTER TABLE dispatch.consignment_notes
    VALIDATE CONSTRAINT chk_cn_customer_lead_present;
ALTER TABLE dispatch.consignment_notes
    ALTER COLUMN customer_lead_id SET NOT NULL;
ALTER TABLE dispatch.consignment_notes
    DROP CONSTRAINT chk_cn_customer_lead_present;

CREATE INDEX idx_cn_tenant_lead_created
    ON dispatch.consignment_notes (tenant_id, customer_lead_id, created_at DESC, id DESC);

COMMENT ON COLUMN dispatch.consignment_notes.customer_lead_id IS
    'The customer lead of the note''s order, copied when the note is created (a note follows its order''s lead scope, ADR 0076 N-9). Not an FK (ADR 0001).';

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS dispatch.idx_cn_tenant_lead_created;
ALTER TABLE dispatch.consignment_notes DROP COLUMN IF EXISTS customer_lead_id;
