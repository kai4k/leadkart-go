-- name: GetTask :one
SELECT * FROM tasks.tasks WHERE id = ${id};
