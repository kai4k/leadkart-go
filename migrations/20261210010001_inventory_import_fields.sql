-- LeadKart Go — products and batches may be imported incomplete (workbook importer, owner
-- 2026-12-09: "import incomplete, and block only the action that needs the field").
--
-- products: dosage_form, pack_size, hsn_code, gst_rate_bps (and gst_rate_id, already nullable)
-- are NULL when an import did not have them; the domain names them in missing_fields and the
-- actions that need them refuse with missing_field. own_brand is new: whether the company sells
-- the product under its own brand, NULL when not known.
--
-- batches: manufacture_date (optional on every batch, owner 2026-12-07), expiry_date,
-- manufacturer_name, manufacturing_licence_number, mrp_paise and purchase_price_paise are NULL
-- when an import did not have them. A batch without an expiry takes stock in but is never
-- reserved or sold. supplier_id is new: the supplier an import resolved the manufacturer to, a
-- soft reference with no foreign key (the supplier lives in the purchase schema; modules never
-- reach into each other's tables).
--
-- operator_person_id is new on both (ADR 0080, preflight H1): an import run by LeadKart staff
-- inside operator scope has no membership of the company, so it records the staff person and
-- leaves created_by_membership_id NULL; a product or batch created by a member (by hand, by a
-- goods receipt or by an import) records the membership. Exactly one of the two is set
-- (chk_*_one_author): every row has one author. Pre-launch, no backfill: a database holding rows
-- written before created_by_membership_id was stored fails this migration; recreate it.
--
-- Every existing CHECK stays: a CHECK passes on NULL (length bounds, the GST slabs, the month-end
-- expiry, expiry after manufacture), so a value that is present keeps every rule. The single
-- create forms keep their required fields in the domain; only imports leave these empty.
--
-- Pre-launch: no backfill. The Down migration restores NOT NULL and fails, deliberately, while
-- any row has a NULL in one of these columns: a rollback must not invent the values.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.products
    ALTER COLUMN dosage_form  DROP NOT NULL,
    ALTER COLUMN pack_size    DROP NOT NULL,
    ALTER COLUMN hsn_code     DROP NOT NULL,
    ALTER COLUMN gst_rate_bps DROP NOT NULL,
    ADD COLUMN own_brand boolean NULL,
    ADD COLUMN operator_person_id uuid NULL,
    ADD CONSTRAINT chk_products_one_author CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1);

COMMENT ON COLUMN inventory.products.own_brand IS
    'Whether the company sells the product under its own brand; NULL when not known (workbook importer).';

ALTER TABLE inventory.batches
    ALTER COLUMN manufacture_date             DROP NOT NULL,
    ALTER COLUMN expiry_date                  DROP NOT NULL,
    ALTER COLUMN manufacturer_name            DROP NOT NULL,
    ALTER COLUMN manufacturing_licence_number DROP NOT NULL,
    ALTER COLUMN mrp_paise                    DROP NOT NULL,
    ALTER COLUMN purchase_price_paise         DROP NOT NULL,
    ADD COLUMN supplier_id uuid NULL,
    ADD COLUMN operator_person_id uuid NULL,
    ADD CONSTRAINT chk_batches_one_author CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1);

COMMENT ON COLUMN inventory.batches.supplier_id IS
    'The purchase supplier an import resolved the batch manufacturer to; NULL when it stayed text. A soft reference: no cross-schema foreign key.';
COMMENT ON COLUMN inventory.batches.expiry_date IS
    'Last day of the printed expiry month. NULL only on an imported batch that had none: such a batch takes stock in but is never reserved or sold.';
COMMENT ON COLUMN inventory.products.operator_person_id IS
    'The LeadKart staff person who imported the product inside operator scope (ADR 0080); NULL otherwise.';
COMMENT ON COLUMN inventory.batches.operator_person_id IS
    'The LeadKart staff person who imported the batch inside operator scope (ADR 0080); NULL otherwise.';
COMMENT ON COLUMN inventory.products.created_by_membership_id IS
    'Audit chain: the membership that created the product (by hand or by an import); NULL only when LeadKart staff imported it inside operator scope (operator_person_id). ADR 0027, ADR 0080.';
COMMENT ON COLUMN inventory.batches.created_by_membership_id IS
    'Audit chain: the membership that created the batch (by hand, by a goods receipt or by an import); NULL only when LeadKart staff imported it inside operator scope (operator_person_id). ADR 0027, ADR 0080.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.batches
    DROP CONSTRAINT chk_batches_one_author,
    DROP COLUMN operator_person_id,
    DROP COLUMN supplier_id,
    ALTER COLUMN purchase_price_paise         SET NOT NULL,
    ALTER COLUMN mrp_paise                    SET NOT NULL,
    ALTER COLUMN manufacturing_licence_number SET NOT NULL,
    ALTER COLUMN manufacturer_name            SET NOT NULL,
    ALTER COLUMN expiry_date                  SET NOT NULL,
    ALTER COLUMN manufacture_date             SET NOT NULL;

COMMENT ON COLUMN inventory.batches.expiry_date IS NULL;
COMMENT ON COLUMN inventory.batches.created_by_membership_id IS
    'Audit chain — Membership that created this batch. NULL = system-bootstrapped (seed / import). Wave 1.5 ADR 0027.';
COMMENT ON COLUMN inventory.products.created_by_membership_id IS
    'Audit chain — Membership that created this product. NULL = system-bootstrapped (seed / import). Wave 1.5 ADR 0027.';

ALTER TABLE inventory.products
    DROP CONSTRAINT chk_products_one_author,
    DROP COLUMN operator_person_id,
    DROP COLUMN own_brand,
    ALTER COLUMN gst_rate_bps SET NOT NULL,
    ALTER COLUMN hsn_code     SET NOT NULL,
    ALTER COLUMN pack_size    SET NOT NULL,
    ALTER COLUMN dosage_form  SET NOT NULL;
-- +goose StatementEnd
