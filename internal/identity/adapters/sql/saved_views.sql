-- Saved list views. Archived, never deleted.

-- name: LockSavedViewOwnerList :exec
SELECT pg_advisory_xact_lock(hashtextextended(
    'identity.saved_views:' || sqlc.arg(tenant_id)::uuid::text || ':'
        || sqlc.arg(owner_id)::uuid::text || ':' || sqlc.arg(list_key)::text, 0));

-- name: CountLiveSavedViews :one
SELECT count(*)
FROM   identity.saved_views
WHERE  tenant_id = sqlc.arg(tenant_id)
  AND  created_by_membership_id = sqlc.arg(owner_id)
  AND  list_key = sqlc.arg(list_key)
  AND  archived_at IS NULL;

-- name: InsertSavedView :exec
INSERT INTO identity.saved_views (
    id, tenant_id, created_by_membership_id, list_key, name, visibility, payload,
    archived_at, created_at, updated_at, alerts
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: GetSavedView :one
SELECT id, tenant_id, created_by_membership_id, list_key, name, visibility, payload,
       archived_at, created_at, updated_at, alerts
FROM   identity.saved_views
WHERE  tenant_id = $1 AND id = $2;

-- name: GetSavedViewForUpdate :one
SELECT id, tenant_id, created_by_membership_id, list_key, name, visibility, payload,
       archived_at, created_at, updated_at, alerts
FROM   identity.saved_views
WHERE  tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: UpdateSavedView :exec
UPDATE identity.saved_views SET
    name = $3, visibility = $4, payload = $5, archived_at = $6, updated_at = $7, alerts = $8
WHERE  tenant_id = $1 AND id = $2;

-- The caller's own live views of a list and the team views of the people above them. Bounded by
-- the cap per person times the reporting depth; the caller orders them.
-- name: ListVisibleSavedViews :many
SELECT id, tenant_id, created_by_membership_id, list_key, name, visibility, payload,
       archived_at, created_at, updated_at, alerts
FROM   identity.saved_views
WHERE  tenant_id = sqlc.arg(tenant_id)
  AND  created_by_membership_id = ANY(sqlc.arg(owner_ids)::uuid[])
  AND  list_key = sqlc.arg(list_key)
  AND  archived_at IS NULL
  AND  (created_by_membership_id = sqlc.arg(owner_id) OR visibility = 'team');

-- Every company's live views of one list that ask to be told about new rows; read under the
-- platform scope by the matcher.
-- name: ListAlertingSavedViews :many
SELECT id, tenant_id, created_by_membership_id, list_key, name, visibility, payload,
       archived_at, created_at, updated_at, alerts
FROM   identity.saved_views
WHERE  list_key = sqlc.arg(list_key) AND alerts AND archived_at IS NULL
ORDER BY tenant_id, id;

-- name: InsertSavedViewDefault :exec
INSERT INTO identity.saved_view_defaults (tenant_id, created_by_membership_id, list_key, view_id, updated_at)
VALUES ($1, $2, $3, $4, $5);

-- name: GetSavedViewDefault :one
SELECT tenant_id, created_by_membership_id, list_key, view_id, updated_at
FROM   identity.saved_view_defaults
WHERE  tenant_id = $1 AND created_by_membership_id = $2 AND list_key = $3;

-- name: GetSavedViewDefaultForUpdate :one
SELECT tenant_id, created_by_membership_id, list_key, view_id, updated_at
FROM   identity.saved_view_defaults
WHERE  tenant_id = $1 AND created_by_membership_id = $2 AND list_key = $3
FOR UPDATE;

-- name: UpdateSavedViewDefault :exec
UPDATE identity.saved_view_defaults SET view_id = $4, updated_at = $5
WHERE  tenant_id = $1 AND created_by_membership_id = $2 AND list_key = $3;
