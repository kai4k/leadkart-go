-- The review queue and the counts other modules read, each a statement of its own so it keeps its
-- own index under a custom and a generic plan.

-- name: CountToReview :one
-- Walks idx_tasks_work_items_review.
SELECT COUNT(*)::bigint
FROM   tasks.work_items
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  reviewer_membership_id = sqlc.arg('reviewer')::uuid
  AND  state = 'in_review'
  AND  NOT is_deleted;

-- name: CountsByAssignee :many
-- Open work of a set of members, over idx_tasks_assignee_due. The three counts are disjoint.
SELECT assigned_to_membership_id,
       COUNT(*) FILTER (WHERE state IN ('pending', 'in_progress'))::bigint AS open_tasks,
       COUNT(*) FILTER (WHERE state = 'overdue')::bigint AS overdue_tasks,
       COUNT(*) FILTER (WHERE state = 'in_review')::bigint AS in_review_tasks
FROM   tasks.work_items
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  assigned_to_membership_id = ANY(sqlc.arg('members')::uuid[])
  AND  state IN ('pending', 'in_progress', 'in_review', 'overdue')
  AND  NOT is_deleted
GROUP  BY assigned_to_membership_id;

-- name: ListReviewQueue :many
-- The to_review box: keyset on (due_at, id) ascending over idx_tasks_work_items_review.
SELECT id, tenant_id, type, priority, state,
       title, description,
       assigned_to_membership_id, assigned_by_membership_id,
       due_at, completed_at, cancelled_at, cancellation_reason,
       batch_id, source_module, source_entity_type, source_entity_id, lead_id,
       created_at, created_by_membership_id,
       review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
FROM   tasks.work_items
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  reviewer_membership_id = sqlc.arg('reviewer')::uuid
  AND  state = 'in_review'
  AND  NOT is_deleted
  AND  (cardinality(sqlc.arg('types')::text[]) = 0 OR type = ANY(sqlc.arg('types')::text[]))
  AND  (cardinality(sqlc.arg('priorities')::text[]) = 0 OR priority = ANY(sqlc.arg('priorities')::text[]))
  AND  (cardinality(sqlc.arg('assignees')::uuid[]) = 0 OR assigned_to_membership_id = ANY(sqlc.arg('assignees')::uuid[]))
  AND  (sqlc.narg('lead_id')::uuid IS NULL OR lead_id = sqlc.narg('lead_id')::uuid)
  AND  (sqlc.narg('batch_id')::uuid IS NULL OR batch_id = sqlc.narg('batch_id')::uuid)
  AND  (sqlc.narg('due_before')::timestamptz IS NULL OR due_at <  sqlc.narg('due_before')::timestamptz)
  AND  (sqlc.narg('due_after')::timestamptz  IS NULL OR due_at >  sqlc.narg('due_after')::timestamptz)
  AND  (sqlc.narg('due_from')::timestamptz IS NULL OR due_at >= sqlc.narg('due_from')::timestamptz)
  AND  (sqlc.narg('due_to')::timestamptz   IS NULL OR due_at <  sqlc.narg('due_to')::timestamptz)
  AND  (sqlc.narg('cursor_due_at')::timestamptz IS NULL OR
        (due_at, id) > (sqlc.narg('cursor_due_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY due_at, id
LIMIT  sqlc.arg('page_size')::int;

-- name: ListDueSoon :many
-- The reminder scan (platform scope), over idx_tasks_work_items_remind. 1440 is the longest reminder.
SELECT id, tenant_id, type, priority, state,
       title, description,
       assigned_to_membership_id, assigned_by_membership_id,
       due_at, completed_at, cancelled_at, cancellation_reason,
       batch_id, source_module, source_entity_type, source_entity_id, lead_id,
       created_at, created_by_membership_id,
       review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
FROM   tasks.work_items
WHERE  due_at > sqlc.arg('as_of')::timestamptz
  AND  due_at <= sqlc.arg('as_of')::timestamptz + interval '1440 minutes'
  AND  due_at - make_interval(mins => remind_before_minutes) <= sqlc.arg('as_of')::timestamptz
  AND  reminded_at IS NULL
  AND  remind_before_minutes > 0
  AND  state IN ('pending', 'in_progress')
  AND  NOT is_deleted
ORDER  BY due_at, id
LIMIT  sqlc.arg('lim')::int;
