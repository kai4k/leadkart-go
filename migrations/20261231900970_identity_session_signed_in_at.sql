-- LeadKart Go - when a session's sign-in happened (ADR 0069 decision (h): a session ends 14 days
-- after sign-in).
--
-- identity.refresh_token_families gains signed_in_at. A company switch opens a new family for the
-- same sign-in and carries it, so the absolute lifetime is counted from it, not from created_at.
--
-- Existing rows take created_at, so a session switched before this migration counts from that
-- switch (nothing is deployed yet, so no such session exists). The default lets a binary older than the column keep inserting during a deploy.
--
-- Down drops the column: the lifetime is counted from created_at again.

-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.refresh_token_families
    ADD COLUMN signed_in_at timestamptz NOT NULL DEFAULT now();

UPDATE identity.refresh_token_families SET signed_in_at = created_at;

COMMENT ON COLUMN identity.refresh_token_families.signed_in_at IS 'When the person signed in; carried through a company switch. The absolute session lifetime is counted from it.';

-- +goose Down
ALTER TABLE identity.refresh_token_families
    DROP COLUMN IF EXISTS signed_in_at;
