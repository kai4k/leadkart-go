-- People (PBI-31): the daily report's mode and due time, daily reports, the once-a-day reminder
-- mark and monthly reviews. Nothing here is deleted: 20261231900501 withholds it.

-- +goose Up
ALTER TABLE people.workday_policies
    ADD COLUMN report_mode       text    NOT NULL DEFAULT 'optional' CHECK (report_mode IN ('off', 'optional', 'required')),
    ADD COLUMN report_due_minute integer NOT NULL DEFAULT 1200 CHECK (report_due_minute BETWEEN 0 AND 1439);

CREATE TABLE people.daily_reports (
    id            uuid        PRIMARY KEY,
    tenant_id     uuid        NOT NULL,
    membership_id uuid        NOT NULL,
    business_date date        NOT NULL,
    notes         text        NOT NULL CHECK (char_length(notes) <= 4000),
    plan          text        NOT NULL CHECK (char_length(plan) <= 2000),
    state         text        NOT NULL CHECK (state IN ('draft', 'submitted', 'approved', 'returned')),
    submitted_at  timestamptz,
    snapshot      jsonb,
    -- every approval and return, oldest first
    reviews       jsonb       NOT NULL DEFAULT '[]',
    created_at    timestamptz NOT NULL,
    updated_at    timestamptz NOT NULL,
    CONSTRAINT daily_reports_member_date UNIQUE (tenant_id, membership_id, business_date)
);
CREATE INDEX idx_daily_reports_date ON people.daily_reports (tenant_id, business_date, id);
CREATE INDEX idx_daily_reports_state ON people.daily_reports (tenant_id, state, business_date, id);
CREATE INDEX idx_daily_reports_submitted ON people.daily_reports (tenant_id, (COALESCE(submitted_at, created_at)), id);
COMMENT ON TABLE people.daily_reports IS 'no-author: written by its member (membership_id)';

ALTER TABLE people.daily_reports ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.daily_reports FORCE ROW LEVEL SECURITY;
CREATE POLICY daily_reports_select ON people.daily_reports FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY daily_reports_insert ON people.daily_reports FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY daily_reports_update ON people.daily_reports FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

CREATE TABLE people.report_due_sent (
    tenant_id     uuid        NOT NULL,
    membership_id uuid        NOT NULL,
    business_date date        NOT NULL,
    sent_at       timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, membership_id, business_date)
);
COMMENT ON TABLE people.report_due_sent IS 'no-author: written by the reminder job';

ALTER TABLE people.report_due_sent ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.report_due_sent FORCE ROW LEVEL SECURITY;
CREATE POLICY report_due_sent_select ON people.report_due_sent FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY report_due_sent_insert ON people.report_due_sent FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY report_due_sent_update ON people.report_due_sent FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

CREATE TABLE people.performance_reviews (
    id                     uuid        PRIMARY KEY,
    tenant_id              uuid        NOT NULL,
    membership_id          uuid        NOT NULL,
    period_month           date        NOT NULL,
    reviewer_membership_id uuid        NOT NULL,
    rating                 smallint    CHECK (rating BETWEEN 1 AND 5),
    strengths              text        NOT NULL,
    improvements           text        NOT NULL,
    goals                  text        NOT NULL,
    manager_note           text        NOT NULL,
    state                  text        NOT NULL CHECK (state IN ('draft', 'shared', 'acknowledged')),
    shared_at              timestamptz,
    amended_at             timestamptz,
    acknowledged_at        timestamptz,
    ack_comment            text        NOT NULL DEFAULT '',
    created_at             timestamptz NOT NULL,
    updated_at             timestamptz NOT NULL,
    CONSTRAINT performance_reviews_member_month UNIQUE (tenant_id, membership_id, period_month)
);
CREATE INDEX idx_performance_reviews_month ON people.performance_reviews (tenant_id, period_month, id);
COMMENT ON TABLE people.performance_reviews IS 'no-author: written by its reviewer (reviewer_membership_id)';

ALTER TABLE people.performance_reviews ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.performance_reviews FORCE ROW LEVEL SECURITY;
CREATE POLICY performance_reviews_select ON people.performance_reviews FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY performance_reviews_insert ON people.performance_reviews FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY performance_reviews_update ON people.performance_reviews FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM people.daily_reports) OR EXISTS (SELECT 1 FROM people.performance_reviews) THEN
        RAISE EXCEPTION 'cannot drop: daily reports or reviews exist';
    END IF;
END $$;
-- +goose StatementEnd
DROP TABLE people.performance_reviews;
DROP TABLE people.report_due_sent;
DROP TABLE people.daily_reports;
ALTER TABLE people.workday_policies DROP COLUMN report_due_minute, DROP COLUMN report_mode;
