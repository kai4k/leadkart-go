-- name: GetMemberLayout :many
SELECT layout, version, updated_at FROM home.member_layouts
WHERE tenant_id = $1 AND membership_id = $2 AND kind = $3;

-- name: LockMemberLayout :many
SELECT layout, version, updated_at FROM home.member_layouts
WHERE tenant_id = $1 AND membership_id = $2 AND kind = $3
FOR UPDATE;

-- name: InsertMemberLayout :execrows
INSERT INTO home.member_layouts (tenant_id, membership_id, kind, layout, version, updated_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (tenant_id, membership_id, kind) DO NOTHING;

-- name: UpdateMemberLayout :exec
UPDATE home.member_layouts SET layout = $4, version = $5, updated_at = $6
WHERE tenant_id = $1 AND membership_id = $2 AND kind = $3;
