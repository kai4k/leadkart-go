-- Test-only seeds and probes of the documents tables, run as the schema owner.

-- name: SeedShareLinks :exec
-- 8,000 links: 3,000 over five companies, one each for 5,000 more.
INSERT INTO documents.share_links (tenant_id, id, kind, source_id,
        token_sha256, expires_at, created_at, created_by_membership_id)
SELECT md5(sqlc.arg(seed)::text || CASE WHEN g < 3000 THEN g % 5 ELSE g - 2995 END)::uuid, md5(sqlc.arg(seed)::text || 'l' || g)::uuid, 'invoice',
       md5(sqlc.arg(seed)::text || 's' || g)::uuid, sha256(convert_to(sqlc.arg(seed)::text || g, 'UTF8')), now() + interval '7 days', now(),
       md5(sqlc.arg(seed)::text || 'm')::uuid
FROM generate_series(0, 7999) g;

-- name: AnyShareLinkOfCompany :one
SELECT source_id::text AS source_id, token_sha256 FROM documents.share_links WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid LIMIT 1;
