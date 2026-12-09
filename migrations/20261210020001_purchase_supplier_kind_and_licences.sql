-- LeadKart Go — suppliers a workbook import brings (workbook importer, owner 2026-12-09: "import
-- incomplete, and block only the action that needs the field").
--
-- kind gains 'supplier': a trading supplier, beside manufacturer, packing and other.
--
-- The licence CHECK tied to kind (a manufacturer holds its drug and manufacturing licence) is
-- dropped: an imported manufacturer may miss them, and the supplier then names them in
-- missing_fields. The rule stays in the domain for a supplier entered by hand (supplier.New), and an
-- edit never clears a licence a manufacturer holds (supplier.Update).
--
-- operator_person_id is new (ADR 0080, preflight H1): an import run by LeadKart staff inside operator
-- scope has no membership of the company, so it records the staff person and leaves
-- created_by_membership_id NULL. Exactly one of the two is set (chk_purchase_suppliers_one_author):
-- every supplier has one author. Every existing row has its creator, so it passes.
--
-- Pre-launch: no backfill. The Down migration fails, deliberately, while a supplier of kind
-- 'supplier', a manufacturer without its licences or a supplier without a membership author exists:
-- a rollback must not invent the values.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.suppliers
    DROP CONSTRAINT suppliers_kind_check,
    DROP CONSTRAINT suppliers_check,
    ADD CONSTRAINT suppliers_kind_check CHECK (kind IN ('manufacturer','supplier','packing','other')),
    ALTER COLUMN created_by_membership_id DROP NOT NULL,
    ADD COLUMN operator_person_id uuid NULL,
    ADD CONSTRAINT chk_purchase_suppliers_one_author CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1);

COMMENT ON COLUMN purchase.suppliers.operator_person_id IS
    'The LeadKart staff person who imported the supplier inside operator scope (ADR 0080); NULL otherwise.';
COMMENT ON COLUMN purchase.suppliers.created_by_membership_id IS
    'The membership that created the supplier (by hand or by an import); NULL only when LeadKart staff imported it inside operator scope (operator_person_id). ADR 0080.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

COMMENT ON COLUMN purchase.suppliers.created_by_membership_id IS NULL;
ALTER TABLE purchase.suppliers
    DROP CONSTRAINT chk_purchase_suppliers_one_author,
    DROP COLUMN operator_person_id,
    ALTER COLUMN created_by_membership_id SET NOT NULL,
    DROP CONSTRAINT suppliers_kind_check,
    ADD CONSTRAINT suppliers_kind_check CHECK (kind IN ('manufacturer','packing','other')),
    ADD CONSTRAINT suppliers_check CHECK (kind <> 'manufacturer' OR (drug_licence <> '' AND mfg_licence <> ''));
-- +goose StatementEnd
