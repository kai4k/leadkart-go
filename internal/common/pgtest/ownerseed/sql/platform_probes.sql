-- Test-only reads and forced states of the platform tables, run as the schema owner (ADR 0004: tests write no SQL of their own).

-- name: ContactIDsByCreatedAsc :many
-- The unpaged reference of a contact list walked oldest first: every id the filters keep, in the walk's order.
SELECT id::text FROM platform.unverified_contacts
WHERE (sqlc.narg(states)::text[] IS NULL OR state = ANY(sqlc.narg(states)::text[]))
  AND (sqlc.narg(name_prefix)::text IS NULL OR contact_name_key LIKE sqlc.narg(name_prefix)::text || '%')
  AND (sqlc.narg(mobile)::text IS NULL OR mobile_e164 = sqlc.narg(mobile)::text)
  AND (sqlc.narg(due_at)::timestamptz IS NULL OR (state = 'busy' AND busy_callback_at <= sqlc.narg(due_at)::timestamptz))
ORDER BY created_at, id;

-- name: ContactIDsByCreatedDesc :many
-- The unpaged reference of a contact list walked newest first.
SELECT id::text FROM platform.unverified_contacts
WHERE (sqlc.narg(states)::text[] IS NULL OR state = ANY(sqlc.narg(states)::text[]))
  AND (sqlc.narg(name_prefix)::text IS NULL OR contact_name_key LIKE sqlc.narg(name_prefix)::text || '%')
  AND (sqlc.narg(mobile)::text IS NULL OR mobile_e164 = sqlc.narg(mobile)::text)
  AND (sqlc.narg(due_at)::timestamptz IS NULL OR (state = 'busy' AND busy_callback_at <= sqlc.narg(due_at)::timestamptz))
ORDER BY created_at DESC, id DESC;

-- name: ContactIDsByName :many
-- The unpaged reference of a contact list in name order.
SELECT id::text FROM platform.unverified_contacts
WHERE contact_name_key LIKE sqlc.arg(name_prefix)::text || '%'
ORDER BY contact_name_key, id;

-- name: BusyContactIDsByCallback :many
-- The unpaged reference of the callback queue: busy contacts by callback time, optionally of a name and due at a time.
SELECT id::text FROM platform.unverified_contacts
WHERE state = 'busy'
  AND (sqlc.narg(name_prefix)::text IS NULL OR contact_name_key LIKE sqlc.narg(name_prefix)::text || '%')
  AND (sqlc.narg(due_at)::timestamptz IS NULL OR busy_callback_at <= sqlc.narg(due_at)::timestamptz)
ORDER BY busy_callback_at, id;

-- name: LiveHolderOfMobile :one
SELECT id::text FROM platform.unverified_contacts WHERE mobile_e164 = $1 AND state = 'verified';

-- name: ThousandthContactByCreated :one
SELECT id::text FROM platform.unverified_contacts ORDER BY created_at, id OFFSET 999 LIMIT 1;

-- name: MakeAllContactsBusyADayAfterCreation :exec
UPDATE platform.unverified_contacts SET state = 'busy', busy_callback_at = created_at + interval '1 day',
  busy_callback_end_at = created_at + interval '1 day 1 hour';

-- name: MakeContactsOfMobilesBusyLongAgo :exec
UPDATE platform.unverified_contacts SET state = 'busy', busy_callback_at = timestamptz '2026-05-01',
  busy_callback_end_at = timestamptz '2026-05-01 01:00' WHERE mobile_e164 = ANY(sqlc.arg(mobiles)::text[]);

-- name: RejectContactAndMoveItToMobile :exec
UPDATE platform.unverified_contacts SET mobile_e164 = sqlc.arg(to_mobile)::text, state = 'rejected' WHERE mobile_e164 = sqlc.arg(from_mobile)::text;

-- name: MoveContactToMobile :exec
UPDATE platform.unverified_contacts SET mobile_e164 = sqlc.arg(to_mobile)::text WHERE mobile_e164 = sqlc.arg(from_mobile)::text;

-- name: VerifyContactClearingItsCallback :exec
UPDATE platform.unverified_contacts SET state = 'verified', busy_callback_at = NULL, busy_callback_end_at = NULL WHERE id = $1;

-- name: PostponeContactCallbackADay :exec
UPDATE platform.unverified_contacts SET busy_callback_at = busy_callback_at + interval '1 day',
  busy_callback_end_at = busy_callback_end_at + interval '1 day' WHERE id = $1;

-- name: RewriteContactsCompact :exec
-- Packs every heap page full, so no page but the last has room for an update to stay HOT (see UpdateStreetOfAThirdOfContacts).
VACUUM (FULL) platform.unverified_contacts;

-- name: VacuumAnalyzeContacts :exec
VACUUM (ANALYZE) platform.unverified_contacts;

-- name: PinSnapshot :one
-- The first statement of a repeatable-read transaction: it takes the snapshot the transaction then holds.
SELECT 1::int;

-- name: UpdateStreetOfAThirdOfContacts :execrows
-- Rows of the heap's last page are left out: that page is the one with room, so an update of its rows could be HOT and leave no dead entry.
UPDATE platform.unverified_contacts SET street = $1 WHERE (hashtext(id::text) % 3) = 0
  AND (ctid::text::point)[0] < (SELECT pg_relation_size('platform.unverified_contacts') / current_setting('block_size')::int) - 1;

-- name: LockAThirdOfContacts :exec
SELECT id FROM platform.unverified_contacts WHERE (hashtext(id::text) % 3) = 0 FOR UPDATE;

-- name: ContactUpdateCountersInTransaction :one
-- How many of this transaction's updates of the contacts table were HOT, and how many there were.
SELECT pg_stat_get_xact_tuples_hot_updated('platform.unverified_contacts'::regclass::oid)::bigint AS hot,
       pg_stat_get_xact_tuples_updated('platform.unverified_contacts'::regclass::oid)::bigint AS updated;

-- name: CountContactsOfIDsWithStreet :one
SELECT count(*) FROM platform.unverified_contacts WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND street = sqlc.arg(street)::text;

-- name: IndexDefinition :one
SELECT pg_get_indexdef(to_regclass(sqlc.arg(qualified_name)::text))::text AS indexdef;

-- name: LeadPurchaseCountAgainstItsRows :one
-- A lead's stored purchase_count, and its stored purchases that are not failed.
SELECT pl.purchase_count, (SELECT count(*) FROM platform.lead_purchases lp WHERE lp.lead_id = pl.id AND lp.state <> 'failed')::bigint AS stored
FROM platform.platform_leads pl;

-- name: LeadSearchTokens :one
SELECT search_tokens FROM platform.platform_leads WHERE id = $1;
