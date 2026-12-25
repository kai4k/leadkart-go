-- name: InsertSignIn :exec
INSERT INTO people.sign_ins (session_id, tenant_id, membership_id, signed_in_at)
VALUES (@session_id, @tenant_id, @membership_id, @signed_in_at)
ON CONFLICT (session_id) DO NOTHING;

-- name: ListSignIns :many
SELECT session_id, tenant_id, membership_id, signed_in_at FROM people.sign_ins
WHERE tenant_id = sqlc.arg('tenant_id') AND membership_id = sqlc.arg('membership_id')
  AND signed_in_at >= sqlc.arg('from_at') AND signed_in_at < sqlc.arg('until_at')
  AND (sqlc.narg('before_at')::timestamptz IS NULL
       OR (signed_in_at, session_id) < (sqlc.narg('before_at')::timestamptz, sqlc.narg('before_id')::uuid))
ORDER BY signed_in_at DESC, session_id DESC
LIMIT sqlc.arg('page_size');

-- name: FirstSignInPerMember :many
SELECT membership_id, min(signed_in_at)::timestamptz AS first_at FROM people.sign_ins
WHERE tenant_id = @tenant_id AND signed_in_at >= @from_at AND signed_in_at < @until_at
GROUP BY membership_id;
