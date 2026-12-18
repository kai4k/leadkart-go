-- Platform module — the do-not-contact register (migration 20261226010008). One row per number ever marked, keyed by the
-- canonical mobile; the only holder of the mark. Every writer of a number takes LockMobile (unverified_contacts.sql) before it
-- reads or writes the row, so a guard that reads it under the lock and a mark that writes it never interleave.

-- name: FindDoNotContactNumber :many
-- The number's entry: no row for a number never marked.
SELECT mobile_e164, marked, reason, version, set_by, set_at
FROM   platform.do_not_contact_numbers
WHERE  mobile_e164 = $1
LIMIT  1;

-- name: ListDoNotContactNumbers :many
-- The entries of the numbers a page of contacts holds (a number never marked has none). Served by the primary key.
SELECT mobile_e164, marked, reason, version, set_by, set_at
FROM   platform.do_not_contact_numbers
WHERE  mobile_e164 = ANY(sqlc.arg(mobiles)::text[]);

-- name: UpsertDoNotContactNumber :exec
INSERT INTO platform.do_not_contact_numbers (mobile_e164, marked, reason, version, set_by, set_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (mobile_e164) DO UPDATE
SET marked = EXCLUDED.marked, reason = EXCLUDED.reason, version = EXCLUDED.version, set_by = EXCLUDED.set_by, set_at = EXCLUDED.set_at;

-- name: ListLeadIDsByMobile :many
-- Every lead that holds this number: the leads that follow the number's mark.
SELECT id FROM platform.platform_leads WHERE mobile_e164 = $1 ORDER BY created_at, id;
