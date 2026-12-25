-- LeadKart Go — leave (PBI-30): the company's leave types, one account per member and leave year, its
-- append-only balance entries and its requests. Nothing is deleted.
-- +goose Up
ALTER TABLE people.workday_policies
    ADD COLUMN leave_year_start_month smallint NOT NULL DEFAULT 4 CHECK (leave_year_start_month BETWEEN 1 AND 12);

CREATE TABLE people.leave_types
(
    id                           uuid    PRIMARY KEY,
    tenant_id                    uuid    NOT NULL,
    code                         text    NOT NULL,
    name                         text    NOT NULL,
    paid                         boolean NOT NULL,
    unlimited                    boolean NOT NULL,
    yearly_quota_half_days       int     NOT NULL,
    carry_forward_max_half_days  int     NOT NULL,
    half_day_allowed             boolean NOT NULL,
    active                       boolean NOT NULL,
    CONSTRAINT leave_types_code CHECK (code ~ '^[A-Z0-9]{1,4}$'),
    CONSTRAINT leave_types_name CHECK (char_length(name) BETWEEN 1 AND 60),
    CONSTRAINT leave_types_half_days CHECK (yearly_quota_half_days BETWEEN 0 AND 730 AND carry_forward_max_half_days BETWEEN 0 AND 730)
);
CREATE UNIQUE INDEX uq_leave_types_code ON people.leave_types (tenant_id, code) WHERE active;
CREATE UNIQUE INDEX uq_leave_types_name ON people.leave_types (tenant_id, lower(name)) WHERE active;
COMMENT ON TABLE people.leave_types IS 'no-author: company settings; the audit trail names who changed them';

CREATE TABLE people.leave_accounts
(
    id            uuid PRIMARY KEY,
    tenant_id     uuid NOT NULL,
    membership_id uuid NOT NULL,
    leave_year    int  NOT NULL
);
CREATE UNIQUE INDEX uq_leave_accounts_member_year ON people.leave_accounts (tenant_id, membership_id, leave_year);
COMMENT ON TABLE people.leave_accounts IS 'no-author: the lock row of one member''s leave year';

CREATE TABLE people.leave_entries
(
    id               uuid        PRIMARY KEY,
    tenant_id        uuid        NOT NULL,
    account_id       uuid        NOT NULL REFERENCES people.leave_accounts (id),
    leave_type_id    uuid        NOT NULL REFERENCES people.leave_types (id),
    kind             text        NOT NULL,
    half_days        int         NOT NULL,
    reason           text        NOT NULL DEFAULT '',
    by_membership_id uuid,
    at               timestamptz NOT NULL,
    CONSTRAINT leave_entries_kind CHECK (kind IN ('grant', 'carry_forward', 'carry_out', 'adjustment'))
);
CREATE INDEX idx_leave_entries_account ON people.leave_entries (tenant_id, account_id);
CREATE UNIQUE INDEX uq_leave_entries_credit ON people.leave_entries (account_id, leave_type_id, kind) WHERE kind <> 'adjustment';
COMMENT ON TABLE people.leave_entries IS 'no-author: an adjustment names who made it; grants are the job''s';

CREATE TABLE people.leave_requests
(
    id               uuid        PRIMARY KEY,
    tenant_id        uuid        NOT NULL,
    account_id       uuid        NOT NULL REFERENCES people.leave_accounts (id),
    membership_id    uuid        NOT NULL,
    leave_type_id    uuid        NOT NULL REFERENCES people.leave_types (id),
    from_date        date        NOT NULL,
    to_date          date        NOT NULL,
    from_half        text        NOT NULL,
    to_half          text        NOT NULL,
    half_days        int         NOT NULL,
    reason           text        NOT NULL DEFAULT '',
    state            text        NOT NULL,
    applied_at       timestamptz NOT NULL,
    manager_at_apply uuid,
    decided_by       uuid,
    decided_at       timestamptz,
    decision_reason  text        NOT NULL DEFAULT '',
    cancelled_by     uuid,
    cancelled_at     timestamptz,
    cancel_reason    text        NOT NULL DEFAULT '',
    CONSTRAINT leave_requests_dates CHECK (from_date <= to_date AND half_days > 0),
    CONSTRAINT leave_requests_halves CHECK (from_half IN ('full', 'second_half') AND to_half IN ('full', 'first_half')),
    CONSTRAINT leave_requests_state CHECK (state IN ('pending', 'approved', 'rejected', 'cancelled'))
);
CREATE INDEX idx_leave_requests_state ON people.leave_requests (tenant_id, state, applied_at, id);
CREATE INDEX idx_leave_requests_state_from ON people.leave_requests (tenant_id, state, from_date, id);
CREATE INDEX idx_leave_requests_member ON people.leave_requests (tenant_id, membership_id, from_date, id);
CREATE INDEX idx_leave_requests_member_applied ON people.leave_requests (tenant_id, membership_id, applied_at, id);
CREATE INDEX idx_leave_requests_from ON people.leave_requests (tenant_id, from_date, id);
CREATE INDEX idx_leave_requests_applied ON people.leave_requests (tenant_id, applied_at, id);
CREATE INDEX idx_leave_requests_dates ON people.leave_requests (tenant_id, to_date, from_date);
COMMENT ON TABLE people.leave_requests IS 'no-author: the row names who asked, decided and cancelled';

ALTER TABLE people.leave_types ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.leave_types FORCE ROW LEVEL SECURITY;
CREATE POLICY leave_types_select ON people.leave_types
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY leave_types_insert ON people.leave_types
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY leave_types_update ON people.leave_types
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE people.leave_accounts ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.leave_accounts FORCE ROW LEVEL SECURITY;
CREATE POLICY leave_accounts_select ON people.leave_accounts
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY leave_accounts_insert ON people.leave_accounts
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY leave_accounts_update ON people.leave_accounts
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE people.leave_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.leave_entries FORCE ROW LEVEL SECURITY;
CREATE POLICY leave_entries_select ON people.leave_entries
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY leave_entries_insert ON people.leave_entries
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE people.leave_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.leave_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY leave_requests_select ON people.leave_requests
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY leave_requests_insert ON people.leave_requests
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY leave_requests_update ON people.leave_requests
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM people.leave_types) OR EXISTS (SELECT 1 FROM people.leave_accounts) THEN
        RAISE EXCEPTION 'people leave tables hold records; refusing to drop them';
    END IF;
END
$$;
-- +goose StatementEnd
DROP TABLE people.leave_requests;
DROP TABLE people.leave_entries;
DROP TABLE people.leave_accounts;
DROP TABLE people.leave_types;
ALTER TABLE people.workday_policies DROP COLUMN leave_year_start_month;
