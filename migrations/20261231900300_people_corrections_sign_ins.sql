-- LeadKart Go — attendance corrections and the sign-in log (PBI-29). Both are records: a correction changes
-- state and is never deleted; a sign-in is written once and never changed.
-- +goose Up
CREATE TABLE people.attendance_corrections
(
    id                  uuid        PRIMARY KEY,
    tenant_id           uuid        NOT NULL,
    membership_id       uuid        NOT NULL,
    business_date       date        NOT NULL,
    start_at            timestamptz,
    end_at              timestamptz,
    reason              text        NOT NULL,
    state               text        NOT NULL,
    requested_by        uuid        NOT NULL,
    requested_at        timestamptz NOT NULL,
    manager_at_request  uuid,
    decided_by          uuid,
    decided_at          timestamptz,
    decision_reason     text        NOT NULL DEFAULT '',
    CONSTRAINT attendance_corrections_times CHECK (start_at IS NOT NULL OR end_at IS NOT NULL),
    CONSTRAINT attendance_corrections_state CHECK (state IN ('pending', 'approved', 'rejected', 'cancelled')),
    CONSTRAINT attendance_corrections_reason CHECK (char_length(reason) BETWEEN 1 AND 500 AND char_length(decision_reason) <= 500)
);

CREATE UNIQUE INDEX uq_attendance_corrections_pending
    ON people.attendance_corrections (tenant_id, membership_id, business_date) WHERE state = 'pending';
CREATE INDEX idx_attendance_corrections_requested ON people.attendance_corrections (tenant_id, requested_at, id);
CREATE INDEX idx_attendance_corrections_date ON people.attendance_corrections (tenant_id, business_date, id);
CREATE INDEX idx_attendance_corrections_member ON people.attendance_corrections (tenant_id, membership_id, business_date, id);
CREATE INDEX idx_attendance_corrections_state ON people.attendance_corrections (tenant_id, state, requested_at, id);
COMMENT ON TABLE people.attendance_corrections IS 'no-author: the row names who asked and who decided';

CREATE TABLE people.sign_ins
(
    session_id    uuid        PRIMARY KEY,
    tenant_id     uuid        NOT NULL,
    membership_id uuid        NOT NULL,
    signed_in_at  timestamptz NOT NULL
);

CREATE INDEX idx_sign_ins_member ON people.sign_ins (tenant_id, membership_id, signed_in_at, session_id);
CREATE INDEX idx_sign_ins_time ON people.sign_ins (tenant_id, signed_in_at);
COMMENT ON TABLE people.sign_ins IS 'no-author: written from a session event, never changed';

-- the register reads every member's days of a date range
CREATE INDEX idx_attendance_days_date ON people.attendance_days (tenant_id, business_date);

ALTER TABLE people.attendance_corrections ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.attendance_corrections FORCE ROW LEVEL SECURITY;
CREATE POLICY attendance_corrections_select ON people.attendance_corrections
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY attendance_corrections_insert ON people.attendance_corrections
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY attendance_corrections_update ON people.attendance_corrections
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE people.sign_ins ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.sign_ins FORCE ROW LEVEL SECURITY;
CREATE POLICY sign_ins_select ON people.sign_ins
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY sign_ins_insert ON people.sign_ins
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM people.attendance_corrections) OR EXISTS (SELECT 1 FROM people.sign_ins) THEN
        RAISE EXCEPTION 'people corrections or sign-ins hold records; refusing to drop them';
    END IF;
END
$$;
-- +goose StatementEnd
DROP INDEX people.idx_attendance_days_date;
DROP TABLE people.sign_ins;
DROP TABLE people.attendance_corrections;
