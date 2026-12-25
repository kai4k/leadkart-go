-- name: InsertPerformanceReview :exec
INSERT INTO people.performance_reviews
    (id, tenant_id, membership_id, period_month, reviewer_membership_id, rating, strengths, improvements, goals, manager_note, state, shared_at, amended_at, acknowledged_at, ack_comment, created_at, updated_at)
VALUES
    (@id, @tenant_id, @membership_id, @period_month, @reviewer_membership_id, sqlc.narg('rating'), @strengths, @improvements, @goals,
     @manager_note, @state, sqlc.narg('shared_at'), sqlc.narg('amended_at'), sqlc.narg('acknowledged_at'), @ack_comment, @created_at, @updated_at);

-- name: GetPerformanceReview :one
SELECT id, tenant_id, membership_id, period_month, reviewer_membership_id, rating, strengths, improvements, goals, manager_note, state, shared_at, amended_at, acknowledged_at, ack_comment, created_at, updated_at
FROM people.performance_reviews WHERE tenant_id = @tenant_id AND id = @id;

-- name: GetPerformanceReviewForUpdate :one
SELECT id, tenant_id, membership_id, period_month, reviewer_membership_id, rating, strengths, improvements, goals, manager_note, state, shared_at, amended_at, acknowledged_at, ack_comment, created_at, updated_at
FROM people.performance_reviews WHERE tenant_id = @tenant_id AND id = @id FOR UPDATE;

-- name: UpdatePerformanceReview :exec
UPDATE people.performance_reviews
SET rating = sqlc.narg('rating'), strengths = @strengths, improvements = @improvements, goals = @goals,
    manager_note = @manager_note, state = @state, shared_at = sqlc.narg('shared_at'), amended_at = sqlc.narg('amended_at'),
    acknowledged_at = sqlc.narg('acknowledged_at'), ack_comment = @ack_comment, updated_at = @updated_at
WHERE tenant_id = @tenant_id AND id = @id;

-- name: ListPerformanceReviews :many
SELECT id, tenant_id, membership_id, period_month, reviewer_membership_id, rating, strengths, improvements, goals, manager_note, state, shared_at, amended_at, acknowledged_at, ack_comment, created_at, updated_at
FROM people.performance_reviews
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]))
  AND (state <> 'draft' OR reviewer_membership_id = sqlc.narg('viewer')::uuid)
  AND (sqlc.narg('state')::text IS NULL OR state = sqlc.narg('state')::text)
  AND (sqlc.narg('month')::date IS NULL OR period_month = sqlc.narg('month')::date)
  AND (sqlc.narg('after_month')::date IS NULL
       OR (period_month, id) < (sqlc.narg('after_month')::date, sqlc.narg('after_id')::uuid))
ORDER BY period_month DESC, id DESC
LIMIT sqlc.arg('page_size');

-- name: ListPerformanceReviewsByMonth :many
SELECT id, tenant_id, membership_id, period_month, reviewer_membership_id, rating, strengths, improvements, goals, manager_note, state, shared_at, amended_at, acknowledged_at, ack_comment, created_at, updated_at
FROM people.performance_reviews
WHERE tenant_id = @tenant_id AND period_month = @period_month AND membership_id = ANY (@members::uuid[])
ORDER BY membership_id;
