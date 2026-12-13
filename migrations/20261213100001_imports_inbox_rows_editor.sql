-- LeadKart Go — the Import inbox records who last edited a to-fix row (lane AUD, ADR 0087).
--
-- A row's payload can be edited before a retry (POST .../inbox/{id}/edit); every such write already
-- leaves an api.write audit row at the edge, and the row itself now carries its last editor so the
-- inbox can show it without a join into the audit log.
--
-- Author columns follow the table's own pair (ADR 0080 precedent, controller ruling H1): an edit runs
-- as a member of the company or as a LeadKart operator inside an impersonation session, who has no
-- membership there. edited_by_membership_id is NULL for the operator, whose person id is
-- edited_by_operator_person_id instead. A row never edited has neither and no edited_at; an edited row
-- has exactly one editor and its edited_at.
--
-- The table-level grants (20261210030002: SELECT, INSERT, UPDATE) cover the new columns; RLS is
-- unchanged. Pre-launch: no backfill; existing rows read as never edited, which the CHECK allows.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE imports.inbox_rows
    ADD COLUMN edited_by_membership_id      uuid        NULL,
    ADD COLUMN edited_by_operator_person_id uuid        NULL,
    ADD COLUMN edited_at                    timestamptz NULL,
    ADD CONSTRAINT chk_imports_inbox_rows_editor CHECK (
        (edited_at IS NULL AND num_nonnulls(edited_by_membership_id, edited_by_operator_person_id) = 0)
        OR (edited_at IS NOT NULL AND num_nonnulls(edited_by_membership_id, edited_by_operator_person_id) = 1));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE imports.inbox_rows
    DROP CONSTRAINT chk_imports_inbox_rows_editor,
    DROP COLUMN edited_at,
    DROP COLUMN edited_by_operator_person_id,
    DROP COLUMN edited_by_membership_id;
-- +goose StatementEnd
