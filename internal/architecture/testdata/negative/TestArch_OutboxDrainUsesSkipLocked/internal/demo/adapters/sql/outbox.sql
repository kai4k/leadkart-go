-- name: Drain :many
SELECT * FROM demo.outbox WHERE NOT forwarded ORDER BY created_at, id LIMIT 10;
