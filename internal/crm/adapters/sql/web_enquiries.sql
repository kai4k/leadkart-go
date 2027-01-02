-- What the public enquiry form received (PBI-74): crm.web_enquiries, append-only.

-- name: InsertWebEnquiry :exec
INSERT INTO crm.web_enquiries (id, tenant_id, lead_id, contact_name, phone_e164, city, pincode, message, existing_lead, received_at)
VALUES (sqlc.arg(id)::uuid, sqlc.arg(tenant_id)::uuid, sqlc.arg(lead_id)::uuid, sqlc.arg(contact_name)::text, sqlc.arg(phone_e164)::text,
        sqlc.arg(city)::text, sqlc.arg(pincode)::text, sqlc.arg(message)::text, sqlc.arg(existing_lead)::bool, sqlc.arg(received_at)::timestamptz);

-- name: ListWebEnquiriesPage :many
SELECT id, tenant_id, lead_id, contact_name, phone_e164, city, pincode, message, existing_lead, received_at
FROM   crm.web_enquiries
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
  AND  (sqlc.narg(cursor_received_at)::timestamptz IS NULL OR
        (received_at, id) < (sqlc.narg(cursor_received_at)::timestamptz, sqlc.narg(cursor_id)::uuid))
ORDER  BY received_at DESC, id DESC
LIMIT  sqlc.arg(page_size)::int;
