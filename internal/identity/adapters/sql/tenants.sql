-- Tenant queries — identity.tenants is non-RLS (each row IS a tenant).
-- Lookups are unscoped; tenant resolution is the load-bearing isolation
-- elsewhere (membership lookup binds the tenant_id GUC for RLS).

-- name: InsertTenant :exec
INSERT INTO identity.tenants (
    id, slug, legal_name, display_name, status, created_at,
    gst_number, pan_number,
    admin_phone, admin_address_street, admin_address_city,
    admin_address_district, admin_address_state, admin_address_state_code,
    admin_address_pincode,
    password_min_length, password_require_uppercase, password_require_lowercase,
    password_require_digit, password_require_symbol,
    password_max_failed_attempts, password_lockout_minutes,
    locale, time_zone, date_format, currency,
    activated_at
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8,
    $9, $10, $11, $12, $13, $14, $15,
    $16, $17, $18, $19, $20, $21, $22,
    $23, $24, $25, $26,
    $27
);

-- name: GetTenantByID :one
SELECT id, slug, legal_name, display_name, status,
       created_at, activated_at, suspended_at,
       gst_number, pan_number,
       admin_phone, admin_address_street, admin_address_city,
       admin_address_district, admin_address_state, admin_address_state_code,
       admin_address_pincode,
       password_min_length, password_require_uppercase, password_require_lowercase,
       password_require_digit, password_require_symbol,
       password_max_failed_attempts, password_lockout_minutes,
       locale, time_zone, date_format, currency, version
FROM   identity.tenants
WHERE  id = $1;

-- name: ListTenantNamesByIDs :many
-- RW3-1: names the companies a page of platform rows points at, one read for the page: a
-- primary-key probe per id. identity.tenants has no row-level security (it is the directory
-- itself), so the ids asked ARE the predicate; nothing but slug and display name is selected.
SELECT id, slug, display_name
FROM   identity.tenants
WHERE  id = ANY(sqlc.arg('tenant_ids')::uuid[]);

-- name: GetTenantByIDForUpdate :one
-- UpdateByID's load: locks the row until the transaction ends, so two section edits of one company
-- serialise and the version check of the second sees the first's commit (C5-1).
SELECT id, slug, legal_name, display_name, status,
       created_at, activated_at, suspended_at,
       gst_number, pan_number,
       admin_phone, admin_address_street, admin_address_city,
       admin_address_district, admin_address_state, admin_address_state_code,
       admin_address_pincode,
       password_min_length, password_require_uppercase, password_require_lowercase,
       password_require_digit, password_require_symbol,
       password_max_failed_attempts, password_lockout_minutes,
       locale, time_zone, date_format, currency, version
FROM   identity.tenants
WHERE  id = $1
FOR UPDATE;

-- name: GetTenantBySlug :one
SELECT id, slug, legal_name, display_name, status,
       created_at, activated_at, suspended_at,
       gst_number, pan_number,
       admin_phone, admin_address_street, admin_address_city,
       admin_address_district, admin_address_state, admin_address_state_code,
       admin_address_pincode,
       password_min_length, password_require_uppercase, password_require_lowercase,
       password_require_digit, password_require_symbol,
       password_max_failed_attempts, password_lockout_minutes,
       locale, time_zone, date_format, currency, version
FROM   identity.tenants
WHERE  slug = $1;

-- name: ListTenantsPage :many
-- The operator's companies list (C3-3): newest first, keyset on (created_at, id) DESC, optionally of
-- one status and/or whose names contain the search. The platform company is not in it (the list puts it
-- first itself). The table is not behind RLS, so the trigram expression below is the one of
-- idx_tenants_search_trgm and that index serves the search; status '' / search '' = off.
SELECT id, slug, legal_name, display_name, status,
       created_at, activated_at, suspended_at,
       gst_number, pan_number,
       admin_phone, admin_address_street, admin_address_city,
       admin_address_district, admin_address_state, admin_address_state_code,
       admin_address_pincode,
       password_min_length, password_require_uppercase, password_require_lowercase,
       password_require_digit, password_require_symbol,
       password_max_failed_attempts, password_lockout_minutes,
       locale, time_zone, date_format, currency, version
FROM   identity.tenants
WHERE  slug <> sqlc.arg('exclude_slug')::text
  AND  (sqlc.arg('status')::text = '' OR status = sqlc.arg('status')::text)
  AND  (sqlc.arg('pattern')::text = ''
        OR (lower(slug) || ' ' || lower(legal_name) || ' ' || lower(display_name)) ILIKE sqlc.arg('pattern')::text)
  AND  (created_at, id) < (sqlc.arg('before_created_at')::timestamptz, sqlc.arg('before_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: CountTenantsByStatus :many
-- The status chips: one grouped read of the whole table.
SELECT status, count(*)::bigint AS total
FROM   identity.tenants
GROUP  BY status;

-- name: UpdateTenant :exec
-- General-purpose update covering UpdateProfile + UpdateStatutory +
-- UpdateAdminContact + UpdateSettings + UpdateDisplayPreferences +
-- Activate + Suspend. Repository writes whatever the aggregate currently says.
--
-- admin_email removed in migration 20260507000008 — current admin
-- email is derived at read-time via JOIN through CompanyOwner role.
UPDATE identity.tenants
SET    legal_name                  = $2,
       display_name                 = $3,
       status                       = $4,
       activated_at                 = $5,
       suspended_at                 = $6,
       gst_number                   = $7,
       pan_number                   = $8,
       admin_phone                  = $9,
       admin_address_street         = $10,
       admin_address_city           = $11,
       admin_address_district       = $12,
       admin_address_state          = $13,
       admin_address_state_code     = $14,
       admin_address_pincode        = $15,
       password_min_length          = $16,
       password_require_uppercase   = $17,
       password_require_lowercase   = $18,
       password_require_digit       = $19,
       password_require_symbol      = $20,
       password_max_failed_attempts = $21,
       password_lockout_minutes     = $22,
       locale                       = $23,
       time_zone                    = $24,
       date_format                  = $25,
       currency                     = $26,
       version                      = $27
WHERE  id = $1;

-- name: SearchTenantsByText :many
-- Cross-tenant tenants search per ADR 0040 (pg_trgm). Backed by
-- idx_tenants_search_trgm (GIN over lower(slug||' '||legal_name||
-- ' '||display_name)).
--
-- Tenants is non-RLS so this runs in any scope; the HTTP layer
-- gates on RequirePlatform anyway. similarity() ranking surfaces
-- closer matches first. Caller MUST bound query length at the
-- boundary (2-100 chars).
SELECT id, slug, legal_name, display_name, status, created_at,
       similarity(
           lower(slug) || ' ' || lower(legal_name) || ' ' || lower(display_name),
           lower(sqlc.arg(query))
       ) AS rank
FROM   identity.tenants
WHERE  (lower(slug) || ' ' || lower(legal_name) || ' ' || lower(display_name))
       ILIKE '%' || lower(sqlc.arg(query)) || '%'
ORDER  BY rank DESC, id DESC
LIMIT  sqlc.arg('limit');
