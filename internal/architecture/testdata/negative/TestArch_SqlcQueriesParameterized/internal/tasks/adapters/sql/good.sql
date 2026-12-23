-- name: GetNote :one
SELECT id FROM tasks.notes WHERE id = $1;
