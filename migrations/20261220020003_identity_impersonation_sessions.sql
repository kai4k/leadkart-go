-- LeadKart Go - impersonation sessions live in Postgres (production lane, Task 12).
--
-- WHY. A platform operator's impersonation session was held in process memory: a deploy ended every
-- open session without an end event, and on two replicas a session opened on one was unknown to the
-- other (its token died at the gate). The session is now a row: it survives a deploy, every replica
-- reads the same one, and the store's writes join the command's unit of work, so a session and its
-- start or end event (identity.impersonation_started.v1 / _ended.v1, common.outbox) commit together.
--
-- WHAT IS STORED. One row per session: the operator, the company, the reason given once at the start
-- (ADR 0045), the operator's Super Admin flag at the start (the session token is downgraded; the end
-- event of a session the process ends itself still names it), the start and the expiry. An end never
-- deletes the row: it sets ended_at and end_reason, once (the UPDATE is guarded by ended_at IS NULL,
-- so of two concurrent ends one wins and one end event is written). The application role holds no
-- DELETE on the table (20261220020004).
--
-- RLS POSITION. No tenant to scope by: a session is the operator's, a platform person, and every read
-- and write runs under the platform scope from internal/identity/adapters/sql/impersonation_sessions.sql
-- (adapters.ImpersonationStorePG). Same position as identity.refresh_token_families.
--
-- No foreign keys: the operator and the company are never deleted (ADR 0071), and the session row is
-- the grant's own record, written in the same unit of work as its audit event.
--
-- Down drops the table; open sessions end with it (their tokens die at the gate).

-- +goose Up
-- arch-test:opt-out-rls (identity.impersonation_sessions belongs to the platform operator, not to a
--   tenant; it is read and written only under the platform scope by adapters.ImpersonationStorePG.
--   Same position as identity.refresh_token_families. See the RLS POSITION paragraph above.)
CREATE TABLE identity.impersonation_sessions (
    id                  uuid        PRIMARY KEY,
    operator_person_id  uuid        NOT NULL,
    target_tenant_id    uuid        NOT NULL,
    reason              text        NOT NULL CHECK (reason <> ''),
    operator_super_user boolean     NOT NULL,
    created_at          timestamptz NOT NULL,
    expires_at          timestamptz NOT NULL,
    ended_at            timestamptz NULL,
    end_reason          text        NULL CHECK (end_reason IN
        ('ended_by_operator', 'expired', 'stamp_rotated', 'signed_in_elsewhere', 'not_started')),
    CONSTRAINT impersonation_sessions_expiry_after_start CHECK (expires_at > created_at),
    CONSTRAINT impersonation_sessions_end_has_reason CHECK ((ended_at IS NULL) = (end_reason IS NULL))
);

COMMENT ON TABLE identity.impersonation_sessions IS 'A platform operator''s impersonation session (ADR 0045, 0069 D2). Ended once (ended_at, end_reason), never deleted. Platform scope only.';

-- An operator's open sessions (GET /platform/impersonation/sessions).
CREATE INDEX idx_impersonation_sessions_operator
    ON identity.impersonation_sessions (operator_person_id) WHERE ended_at IS NULL;

-- The janitor's expired-but-open sessions.
CREATE INDEX idx_impersonation_sessions_expiry
    ON identity.impersonation_sessions (expires_at) WHERE ended_at IS NULL;

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON identity.impersonation_sessions TO leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS identity.impersonation_sessions;
