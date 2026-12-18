-- Supply console (Task 9): a contact can be marked do-not-contact, and staff can look up who holds a mobile.
--
-- do_not_contact is the contact's own state beside its lifecycle state: while it is on, no call is started, the contact
-- cannot be verified or put on callback, and (event-driven, a second aggregate) its lead is taken off the marketplace.
-- Lifting it does not list the lead again, and a purchase already made is untouched. The reason, who set it and when are kept
-- for the audit (the outbox row is the audit trail too). Pre-launch: no backfill; every existing contact is "off".
--
-- The mobile lookups (a live contact, a lead, a rejected contact by mobile) run on idx_uvc_mobile and idx_pl_mobile, which
-- exist; the lookup that serialises two writers of one mobile is an advisory lock taken by the writer, not an index. The
-- three indexes below serve the console's lists (newest first, callbacks due, a contact's calls).
-- +goose Up
-- +goose StatementBegin

ALTER TABLE platform.unverified_contacts
    ADD COLUMN IF NOT EXISTS do_not_contact boolean     NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS dnc_reason     text        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS dnc_set_at     timestamptz NULL,
    ADD COLUMN IF NOT EXISTS dnc_set_by     uuid        NULL;

ALTER TABLE platform.unverified_contacts
    ADD CONSTRAINT unverified_contacts_dnc_check CHECK (
        (do_not_contact AND dnc_reason <> '' AND dnc_set_at IS NOT NULL) OR NOT do_not_contact
    );

-- The supply console's lists walk an index in their sort and stop at the page: both created_at sorts walk idx_uvc_created
-- (one btree, either direction), the callback queue walks idx_uvc_callback (busy contacts only), and a contact's calls walk
-- idx_vc_contact_keyset. The three are gated by TestContactListStatements_WalkTheirIndex.
CREATE INDEX IF NOT EXISTS idx_uvc_created ON platform.unverified_contacts (created_at, id);
CREATE INDEX IF NOT EXISTS idx_uvc_callback ON platform.unverified_contacts (busy_callback_at, id) WHERE state = 'busy';
CREATE INDEX IF NOT EXISTS idx_vc_contact_keyset ON platform.verification_calls (contact_id, logged_at, id);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS platform.idx_vc_contact_keyset;
DROP INDEX IF EXISTS platform.idx_uvc_callback;
DROP INDEX IF EXISTS platform.idx_uvc_created;

ALTER TABLE platform.unverified_contacts
    DROP CONSTRAINT IF EXISTS unverified_contacts_dnc_check,
    DROP COLUMN IF EXISTS dnc_set_by, DROP COLUMN IF EXISTS dnc_set_at, DROP COLUMN IF EXISTS dnc_reason,
    DROP COLUMN IF EXISTS do_not_contact;

-- +goose StatementEnd
