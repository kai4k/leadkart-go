-- name: Peek :many
SELECT * FROM demo.outbox
ORDER BY created_at
LIMIT 10;
