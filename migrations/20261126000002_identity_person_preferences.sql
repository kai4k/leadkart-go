-- Per-person look-and-feel preferences (GET/PUT /api/v1/auth/me/preferences).
--
-- One row per PERSON, not per company: the look follows the person into every company they act
-- in, so the table has no tenant_id and no RLS (like identity.persons). A row is never deleted
-- (owner rule: no deletes); the API upserts it. The CHECK lists repeat the web client's value lists
-- (features/preferences/schema.ts) so a bad value can not be stored even by a bug.

-- +goose Up
-- +goose StatementBegin

-- arch-test:opt-out-rls (identity.person_preferences is one row per PERSON across every company, like
-- identity.persons: it has no tenant_id, so there is no tenant to filter on. Rows are keyed and read by the
-- token subject only; the person is never taken from a path, query or body.)
CREATE TABLE identity.person_preferences (
    person_id      uuid        PRIMARY KEY REFERENCES identity.persons(id),
    palette        text        NOT NULL CHECK (palette IN ('iris','ocean','coral','emerald')),
    mode           text        NOT NULL CHECK (mode IN ('light','dark','auto')),
    dock           text        NOT NULL CHECK (dock IN ('bottom','side')),
    auto_hide_dock boolean     NOT NULL,
    density        text        NOT NULL CHECK (density IN ('comfortable','compact')),
    transparency   text        NOT NULL CHECK (transparency IN ('glass','reduced','off')),
    updated_at     timestamptz NOT NULL
);

COMMENT ON TABLE identity.person_preferences IS
    'A person''s saved look (palette, mode, dock, density, transparency). One row per person across all companies; never deleted.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS identity.person_preferences;

-- +goose StatementEnd
