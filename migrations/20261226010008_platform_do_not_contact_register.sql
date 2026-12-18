-- The do-not-contact mark belongs to the phone number (marketplace Go part B, fix wave 3).
--
-- The mark is the person's request about their phone, so every contact and every lead that holds the number must obey it. It
-- used to be a flag on each contact: marking one contact of a number left a live twin of it (a contact created after the first
-- was rejected) and a lead callable. Now the register platform.do_not_contact_numbers, keyed by the canonical mobile, is the
-- only holder of the mark: mark and lift write only it (one aggregate, under the number's advisory lock), every guard reads it
-- under the same lock, and a contact's read shows it from here. The contact's own flag and its check are dropped.
--
-- version counts the changes of the number's mark. The change event carries it, and a lead stores the last version it applied
-- (dnc_version) with the state it set (dnc_on), so it follows the register by version and a late or repeated event does nothing.
-- The reason, who and when are the last change's; the outbox rows of the events are the audit trail of every change (no history
-- table). Pre-launch: no backfill; every number is "off" and every lead has applied no change.
-- The Up block can be run again (the privilege repair re-runs it): the table, the policy and the columns are created only if missing.
-- +goose Up
-- +goose StatementBegin

CREATE TABLE IF NOT EXISTS platform.do_not_contact_numbers (
    mobile_e164 text        PRIMARY KEY CHECK (mobile_e164 ~ '^\+91[0-9]{10}$'),
    marked      boolean     NOT NULL,
    reason      text        NOT NULL CHECK (length(reason) > 0 AND length(reason) <= 500),
    version     bigint      NOT NULL CHECK (version >= 1),
    set_by      uuid        NOT NULL,
    set_at      timestamptz NOT NULL
);

ALTER TABLE platform.do_not_contact_numbers ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.do_not_contact_numbers FORCE  ROW LEVEL SECURITY;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'platform' AND tablename = 'do_not_contact_numbers'
                   AND policyname = 'dnc_platform_only') THEN
        CREATE POLICY dnc_platform_only ON platform.do_not_contact_numbers
            FOR ALL
            USING (app.is_platform())
            WITH CHECK (app.is_platform());
    END IF;
END
$$;

COMMENT ON TABLE platform.do_not_contact_numbers IS
    'The do-not-contact register: one row per phone number that was ever marked, the only holder of the mark. Platform-only. Never deleted (ADR 0071): a lift sets marked to false and moves the version.';

ALTER TABLE platform.unverified_contacts
    DROP CONSTRAINT IF EXISTS unverified_contacts_dnc_check,
    DROP COLUMN IF EXISTS dnc_set_by, DROP COLUMN IF EXISTS dnc_set_at, DROP COLUMN IF EXISTS dnc_reason,
    DROP COLUMN IF EXISTS do_not_contact;

ALTER TABLE platform.platform_leads
    ADD COLUMN IF NOT EXISTS dnc_version bigint  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS dnc_on      boolean NOT NULL DEFAULT false;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE ON platform.do_not_contact_numbers TO leadkart_app;
        REVOKE DELETE ON platform.do_not_contact_numbers FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a number was ever marked.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM platform.do_not_contact_numbers) THEN
        RAISE EXCEPTION 'migration 20261226010008 down: do-not-contact numbers exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

ALTER TABLE platform.platform_leads DROP COLUMN IF EXISTS dnc_on, DROP COLUMN IF EXISTS dnc_version;

ALTER TABLE platform.unverified_contacts
    ADD COLUMN IF NOT EXISTS do_not_contact boolean     NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS dnc_reason     text        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS dnc_set_at     timestamptz NULL,
    ADD COLUMN IF NOT EXISTS dnc_set_by     uuid        NULL;
ALTER TABLE platform.unverified_contacts
    ADD CONSTRAINT unverified_contacts_dnc_check CHECK (
        (do_not_contact AND dnc_reason <> '' AND dnc_set_at IS NOT NULL) OR NOT do_not_contact
    );

DROP TABLE IF EXISTS platform.do_not_contact_numbers;

-- +goose StatementEnd
