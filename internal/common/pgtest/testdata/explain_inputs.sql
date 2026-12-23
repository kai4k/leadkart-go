-- The statement text the numbering tests feed numberPlaceholders, and the numbering they expect.
-- Never run: a plain "-- name:" block per statement, read by ShippedStatement.

-- name: LeftOutNotNullArg :many
SELECT id FROM t WHERE tenant_id = $1 AND without_lead = sqlc.arg('without_lead')
		AND (sqlc.narg('cursor')::uuid IS NULL OR id > sqlc.narg('cursor')) LIMIT sqlc.arg('page_size');

-- name: LeftOutNarg :many
SELECT id FROM t WHERE tenant_id = $1 AND (sqlc.narg('cursor')::uuid IS NULL OR id > sqlc.narg('cursor'))
		LIMIT sqlc.arg('page_size');

-- name: BareAndQuotedMacros :many
SELECT id FROM t WHERE tenant_id = sqlc.arg(tenant_id)::uuid
		AND (sqlc.narg('actor')::uuid IS NULL OR m.tenant_id = sqlc.arg('tenant_id')::uuid) LIMIT sqlc.arg(page_size);

-- name: BareAndQuotedMacrosNumbered :many
SELECT id FROM t WHERE tenant_id = $1::uuid
		AND ($2::uuid IS NULL OR m.tenant_id = $1::uuid) LIMIT $3;

-- name: EmbedOfAlias :many
SELECT sqlc.embed(a), r.id AS reversed_by_id FROM t a LEFT JOIN t r ON r.of = a.id WHERE a.id = sqlc.arg('id');

-- name: EmbedOfAliasNumbered :many
SELECT a.*, r.id AS reversed_by_id FROM t a LEFT JOIN t r ON r.of = a.id WHERE a.id = $1;
