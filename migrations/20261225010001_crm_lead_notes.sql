-- W3 lists 3b, Task 13: notes on a lead. A note is a line of text a person wrote about a lead, written
-- once and never edited or removed (ADR 0071). A correction is a newer note. The table has no UPDATE or
-- DELETE policy; migration 20261225010002 takes UPDATE and DELETE from the application role as well, and
-- pg.TablePrivilegeExceptions pins the table to SELECT and INSERT.
--
-- by_name is the author's name as an imported workbook wrote it (kept when no member matched it);
-- import_id and source_key identify the workbook row that carried the note, so the same row replayed is
-- the same note (the unique index below). A typed note has none of the three.
--
-- Additive. Nothing is rewritten; pre-launch, nothing to backfill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE crm.lead_notes (
    id                       uuid        PRIMARY KEY,
    tenant_id                uuid        NOT NULL,
    lead_id                  uuid        NOT NULL,
    body                     text        NOT NULL CHECK (char_length(body) BETWEEN 1 AND 2000),
    created_by_membership_id uuid        NOT NULL,
    by_name                  text        NOT NULL DEFAULT '' CHECK (char_length(by_name) <= 200),
    import_id                uuid        NULL,
    source_key               text        NULL,
    created_at               timestamptz NOT NULL,
    CONSTRAINT fk_lead_notes_lead
        FOREIGN KEY (lead_id, tenant_id) REFERENCES crm.crm_leads (id, tenant_id) ON DELETE RESTRICT,
    -- an import and its source key come together
    CONSTRAINT chk_lead_notes_import_pair CHECK ((import_id IS NULL) = (source_key IS NULL))
);

-- A lead's notes, newest first (the detail pane and the notes read).
CREATE INDEX idx_lead_notes_tenant_lead_created
    ON crm.lead_notes (tenant_id, lead_id, created_at DESC, id DESC);

-- One note per workbook row: the replay of an import finds the note there.
CREATE UNIQUE INDEX uq_lead_notes_import_source
    ON crm.lead_notes (tenant_id, import_id, source_key) WHERE import_id IS NOT NULL;

ALTER TABLE crm.lead_notes ENABLE ROW LEVEL SECURITY;
ALTER TABLE crm.lead_notes FORCE  ROW LEVEL SECURITY;

CREATE POLICY lead_notes_select ON crm.lead_notes
    FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY lead_notes_insert ON crm.lead_notes
    FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- Append-only: no UPDATE or DELETE policy (default deny on FORCE RLS).

COMMENT ON TABLE crm.lead_notes IS
    'LeadNote aggregate (W3 lists 3b). Append-only: written once, never edited or removed. Tenant-scoped FORCE RLS.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS crm.lead_notes;

-- +goose StatementEnd
