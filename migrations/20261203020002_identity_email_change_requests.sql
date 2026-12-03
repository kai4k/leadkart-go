-- Admin-managed sign-in (ADR 0078): a member asks for their sign-in email to change, with a reason;
-- an administrator of their company who outranks them decides, or LeadKart staff do (the requester is a
-- company owner or a super-admin member: approver = 'platform'; staff may decide any request). Approving
-- changes identity.persons.email in the same transaction. The row is the request and its audit trail;
-- nothing is deleted.
--
-- created_by_membership_id is the requester (the audit-chain column). A decision names exactly one
-- decider: a member of the company (decided_by_membership_id) or LeadKart staff (decided_by_operator_id,
-- the operator's person), never the requester. One pending request per person across every company
-- (uq_email_change_requests_pending; the app supersedes one in the same company).

-- +goose Up
-- +goose StatementBegin

CREATE TABLE identity.email_change_requests (
    id                       uuid        PRIMARY KEY,
    tenant_id                uuid        NOT NULL REFERENCES identity.tenants (id),
    created_by_membership_id uuid        NOT NULL,
    person_id                uuid        NOT NULL REFERENCES identity.persons (id),
    current_email            text        NOT NULL CHECK (length(current_email) BETWEEN 3 AND 254),
    new_email                text        NOT NULL CHECK (length(new_email) BETWEEN 3 AND 254),
    reason                   text        NOT NULL CHECK (length(reason) BETWEEN 1 AND 500),
    approver                 text        NOT NULL CHECK (approver IN ('company', 'platform')),
    state                    text        NOT NULL CHECK (state IN ('pending', 'approved', 'denied', 'cancelled')),
    decided_by_membership_id uuid        NULL,
    decided_by_operator_id   uuid        NULL REFERENCES identity.persons (id),
    decided_at               timestamptz NULL,
    decision_reason          text        NULL CHECK (decision_reason IS NULL OR length(decision_reason) BETWEEN 1 AND 500),
    cancel_cause             text        NULL CHECK (cancel_cause IS NULL
                                             OR cancel_cause IN ('withdrawn', 'superseded', 'requester_left', 'email_changed')),
    created_at               timestamptz NOT NULL,
    updated_at               timestamptz NOT NULL,
    CONSTRAINT fk_email_change_requests_requester
        FOREIGN KEY (created_by_membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id),
    CONSTRAINT fk_email_change_requests_decider
        FOREIGN KEY (decided_by_membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id),
    CONSTRAINT ck_email_change_requests_one_decider
        CHECK (decided_by_membership_id IS NULL OR decided_by_operator_id IS NULL),
    CONSTRAINT ck_email_change_requests_no_self_decision
        CHECK (decided_by_membership_id IS DISTINCT FROM created_by_membership_id
               AND decided_by_operator_id IS DISTINCT FROM person_id),
    CONSTRAINT ck_email_change_requests_decided
        CHECK ((state = 'pending') = (decided_at IS NULL)),
    CONSTRAINT ck_email_change_requests_cancel_cause
        CHECK ((state = 'cancelled') = (cancel_cause IS NOT NULL)),
    -- An approved or denied request names exactly one decider; a pending or cancelled one none.
    CONSTRAINT ck_email_change_requests_decider_named
        CHECK ((state IN ('approved', 'denied'))
               = ((decided_by_membership_id IS NOT NULL) <> (decided_by_operator_id IS NOT NULL))),
    -- A deny carries its reason, and only a deny does.
    CONSTRAINT ck_email_change_requests_decision_reason
        CHECK ((state = 'denied') = (decision_reason IS NOT NULL))
);

-- One pending request per person, whatever the company.
CREATE UNIQUE INDEX uq_email_change_requests_pending
    ON identity.email_change_requests (person_id) WHERE state = 'pending';

-- A company's queue, oldest first.
CREATE INDEX idx_email_change_requests_queue
    ON identity.email_change_requests (approver, tenant_id, created_at, id) WHERE state = 'pending';
-- The staff queue: every company's pending requests, oldest first (staff may decide any; the
-- approver is a filter on the few pending rows).
CREATE INDEX idx_email_change_requests_platform_queue
    ON identity.email_change_requests (created_at, id) WHERE state = 'pending';

-- The requester's history, newest first.
CREATE INDEX idx_email_change_requests_requester
    ON identity.email_change_requests (tenant_id, created_by_membership_id, created_at DESC, id DESC);

ALTER TABLE identity.email_change_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE identity.email_change_requests FORCE  ROW LEVEL SECURITY;

CREATE POLICY email_change_requests_select ON identity.email_change_requests
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY email_change_requests_insert ON identity.email_change_requests
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY email_change_requests_update ON identity.email_change_requests
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- Never deleted (ADR 0071): 20261203020005 takes DELETE away from the application role.

COMMENT ON TABLE identity.email_change_requests IS
    'ADR 0078. A member''s request to change their sign-in email, and its decision. Never deleted: the application role holds no DELETE.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS identity.email_change_requests;

-- +goose StatementEnd
