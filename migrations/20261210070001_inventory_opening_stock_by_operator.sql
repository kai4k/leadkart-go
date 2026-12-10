-- LeadKart Go — an imported batch's opening stock may be posted by LeadKart staff (workbook
-- importer Task 7; preflight H1, ADR 0080).
--
-- The products and batches kinds of the workbook importer post each batch's opening stock as one
-- inbound movement, in the same chunk transaction as the batch. An import run by LeadKart staff
-- inside operator scope (the CLI's impersonation session, ADR 0076) has no membership of the
-- company, so the movement records the staff person in operator_person_id and leaves
-- actor_membership_id NULL, exactly as the batch it opens (20261210010001). Every other movement
-- (a member's hand movement, a goods receipt, a reservation, a shipment) keeps its membership.
-- Exactly one of the two is set (chk_stock_movements_one_author): every ledger row has one author.
--
-- The ledger stays append-only: no UPDATE or DELETE policy is added.
--
-- Pre-launch: no backfill. The Down migration restores NOT NULL and fails, deliberately, while a
-- movement posted by staff exists: a rollback must not invent its author.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.stock_movements
    ALTER COLUMN actor_membership_id DROP NOT NULL,
    ADD COLUMN operator_person_id uuid NULL,
    ADD CONSTRAINT chk_stock_movements_one_author CHECK (num_nonnulls(actor_membership_id, operator_person_id) = 1);

COMMENT ON COLUMN inventory.stock_movements.operator_person_id IS
    'The LeadKart staff person who posted the movement inside operator scope (an imported batch''s opening stock, ADR 0080); NULL otherwise.';
COMMENT ON COLUMN inventory.stock_movements.actor_membership_id IS
    'The membership that posted the movement; NULL only when LeadKart staff posted an imported batch''s opening stock inside operator scope (operator_person_id). ADR 0080.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.stock_movements
    DROP CONSTRAINT chk_stock_movements_one_author,
    DROP COLUMN operator_person_id,
    ALTER COLUMN actor_membership_id SET NOT NULL;

COMMENT ON COLUMN inventory.stock_movements.actor_membership_id IS NULL;
-- +goose StatementEnd
