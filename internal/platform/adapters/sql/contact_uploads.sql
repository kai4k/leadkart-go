-- Platform module — bulk contact uploads (marketplace D15). Platform-only table.

-- name: InsertContactUpload :exec
INSERT INTO platform.contact_uploads (id, file_name, row_count, created_count, uploaded_by_membership_id, uploaded_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: UpdateContactUpload :exec
UPDATE platform.contact_uploads SET
    row_count = $2, created_count = $3,
    approval_tier = $4, approval_sale_limit = $5, approval_price_override_paisa = $6, approval_reason = $7,
    approved_by_membership_id = $8, approved_at = $9, approval_base_price_paisa = $10
WHERE id = $1;

-- name: GetContactUploadByID :one
SELECT id, file_name, row_count, created_count, uploaded_by_membership_id, uploaded_at,
       approval_tier, approval_sale_limit, approval_price_override_paisa, approval_reason, approved_by_membership_id, approved_at, approval_base_price_paisa
FROM   platform.contact_uploads
WHERE  id = $1;

-- name: GetContactUploadByIDForUpdate :one
-- The upload's row lock: two chunks, or two approvals, of one upload queue here.
SELECT id, file_name, row_count, created_count, uploaded_by_membership_id, uploaded_at,
       approval_tier, approval_sale_limit, approval_price_override_paisa, approval_reason, approved_by_membership_id, approved_at, approval_base_price_paisa
FROM   platform.contact_uploads
WHERE  id = $1
FOR UPDATE;

-- name: ListContactUploadsNewest :many
-- Uploads by upload time, newest first (the default): one walk of idx_cu_uploaded, no filter, so the walk reads the page and no more.
SELECT id, file_name, row_count, created_count, uploaded_by_membership_id, uploaded_at,
       approval_tier, approval_sale_limit, approval_price_override_paisa, approval_reason, approved_by_membership_id, approved_at, approval_base_price_paisa
FROM   platform.contact_uploads
WHERE  (uploaded_at, id) < (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY uploaded_at DESC, id DESC
LIMIT  sqlc.arg(page_size);

-- name: ListContactUploadsOldest :many
-- Uploads by upload time, oldest first: the same index read backward.
SELECT id, file_name, row_count, created_count, uploaded_by_membership_id, uploaded_at,
       approval_tier, approval_sale_limit, approval_price_override_paisa, approval_reason, approved_by_membership_id, approved_at, approval_base_price_paisa
FROM   platform.contact_uploads
WHERE  (uploaded_at, id) > (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY uploaded_at ASC, id ASC
LIMIT  sqlc.arg(page_size);

-- name: CountUploadContactStates :many
-- The contacts of a page's uploads by state, how many of them the approval verified (verified by the batch at or after the approval, read off the lead its publish wrote), and
-- how many of the open ones (new, in call, busy) the approval would still verify: not marked do-not-contact, not declined on a call (the
-- latest call that asked consent was answered No) and, once approved, created at or before the approval: the progress an upload shows. Read for the page's uploads only (at most a page), each by idx_uvc_upload.
SELECT c.upload_id, c.state, count(*)::bigint AS n,
       count(*) FILTER (WHERE c.state = 'verified' AND c.verified_at >= u.approved_at
                        AND EXISTS (SELECT 1 FROM platform.platform_leads l WHERE l.id = c.platform_lead_id AND l.verified_via = 'batch'))::bigint AS n_by_approval,
       count(*) FILTER (WHERE c.state IN ('new', 'in_call', 'busy')
                        AND (u.approved_at IS NULL OR c.created_at <= u.approved_at)
                        AND NOT EXISTS (SELECT 1 FROM platform.do_not_contact_numbers d WHERE d.mobile_e164 = c.mobile_e164 AND d.marked)
                        AND COALESCE((SELECT vc.consent_given FROM platform.verification_calls vc WHERE vc.contact_id = c.id AND vc.consent_given IS NOT NULL ORDER BY vc.logged_at DESC, vc.id DESC LIMIT 1), true))::bigint AS n_open
FROM   platform.unverified_contacts c
JOIN   platform.contact_uploads u ON u.id = c.upload_id
WHERE  c.upload_id = ANY(sqlc.arg(ids)::uuid[])
GROUP  BY c.upload_id, c.state;

-- name: ListUploadsStillOpen :many
-- Which of the given uploads still have a contact an approval would verify (open, created at or before the approval, not marked do-not-contact,
-- not declined on a call: the same contacts [ListOpenUploadContactIDs] lists): one probe per upload that
-- stops at its first such contact, never a count of the upload's contacts. What the list reads to tell approving from approved.
SELECT u.id
FROM   platform.contact_uploads u
WHERE  u.id = ANY(sqlc.arg(ids)::uuid[])
AND    EXISTS (SELECT 1 FROM platform.unverified_contacts c
               WHERE c.upload_id = u.id AND c.state IN ('new', 'in_call', 'busy')
               AND c.created_at <= u.approved_at
               AND NOT EXISTS (SELECT 1 FROM platform.do_not_contact_numbers d WHERE d.mobile_e164 = c.mobile_e164 AND d.marked)
               AND COALESCE((SELECT vc.consent_given FROM platform.verification_calls vc WHERE vc.contact_id = c.id AND vc.consent_given IS NOT NULL ORDER BY vc.logged_at DESC, vc.id DESC LIMIT 1), true));

-- name: ListOpenUploadContactIDs :many
-- The ids, in id order after after_id, of an upload's contacts still in the queue (new, in call, busy) whose number is not marked
-- do-not-contact and whose latest consent answer on a call is not No, created at or before the approval (a contact that landed later is not the approver's to verify): what the approval verifies, a page at a time.
SELECT c.id
FROM   platform.unverified_contacts c
WHERE  c.upload_id = sqlc.arg(upload_id)::uuid
AND    c.state IN ('new', 'in_call', 'busy')
AND    c.created_at <= sqlc.arg(created_through)::timestamptz
AND    c.id > sqlc.arg(after_id)::uuid
AND    NOT EXISTS (SELECT 1 FROM platform.do_not_contact_numbers d WHERE d.mobile_e164 = c.mobile_e164 AND d.marked)
AND COALESCE((SELECT vc.consent_given FROM platform.verification_calls vc WHERE vc.contact_id = c.id AND vc.consent_given IS NOT NULL ORDER BY vc.logged_at DESC, vc.id DESC LIMIT 1), true)
ORDER  BY c.id
LIMIT  sqlc.arg(page_size);
