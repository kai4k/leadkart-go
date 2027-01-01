-- WorkItem queries — tasks.work_items is RLS+FORCE per ADR 0006 +
-- migration 20260604000001. Reads/writes flow through RLS: only the
-- current tenant's rows are visible unless app.is_platform=true.
--
-- Slice 1 surfaces:
--   InsertWorkItem            → repo Add path
--   GetWorkItemByID           → repo GetByID + UpdateByID load path
--   GetOpenWorkItemBySource   → auto-complete-by-source lookup
--   UpdateWorkItem            → repo UpdateByID persist path
--   ListWorkItemsPage         → cursor-paginated list per ADR 0038
--   ListOverdueCandidates     → periodic overdue-scan job
--   DashboardCounts           → per-membership / per-team tallies

-- name: InsertWorkItem :exec
INSERT INTO tasks.work_items (
    id, tenant_id, type, priority, state,
    title, description,
    assigned_to_membership_id, assigned_by_membership_id,
    due_at, completed_at, cancelled_at, cancellation_reason,
    batch_id, source_module, source_entity_type, source_entity_id, lead_id,
    created_at, created_by_membership_id,
    review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date
) VALUES (
    $1, $2, $3, $4, $5,
    $6, $7,
    $8, $9,
    $10, $11, $12, $13,
    $14, $15, $16, $17, $18,
    $19, $20,
    $21, $22, $23, $24, $25, $26, $27
);

-- name: GetWorkItemByID :one
SELECT id, tenant_id, type, priority, state,
       title, description,
       assigned_to_membership_id, assigned_by_membership_id,
       due_at, completed_at, cancelled_at, cancellation_reason,
       batch_id, source_module, source_entity_type, source_entity_id, lead_id,
       created_at, created_by_membership_id,
       review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
FROM   tasks.work_items
WHERE  tenant_id = $1
  AND  id = $2
  AND  NOT is_deleted;

-- name: GetWorkItemByIDForUpdate :one
-- The UpdateByID load path: the row is locked until the transaction ends, so two writers on one
-- task are serialised and the second sees the first's committed state (no lost update). The tenant
-- predicate is explicit, not RLS alone.
SELECT id, tenant_id, type, priority, state,
       title, description,
       assigned_to_membership_id, assigned_by_membership_id,
       due_at, completed_at, cancelled_at, cancellation_reason,
       batch_id, source_module, source_entity_type, source_entity_id, lead_id,
       created_at, created_by_membership_id,
       review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
FROM   tasks.work_items
WHERE  tenant_id = $1
  AND  id = $2
  AND  NOT is_deleted
FOR UPDATE;

-- name: GetOpenWorkItemBySource :one
SELECT id, tenant_id, type, priority, state,
       title, description,
       assigned_to_membership_id, assigned_by_membership_id,
       due_at, completed_at, cancelled_at, cancellation_reason,
       batch_id, source_module, source_entity_type, source_entity_id, lead_id,
       created_at, created_by_membership_id,
       review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
FROM   tasks.work_items
WHERE  source_entity_type = $1
  AND  source_entity_id   = $2
  AND  state IN ('pending', 'in_progress', 'in_review')
  AND  NOT is_deleted
LIMIT  1;

-- name: UpdateWorkItem :execrows
-- Persists the mutable WorkItem state. tenant_id + type + source_* +
-- created_at + created_by_membership_id are aggregate-immutable. The write is conditional on the
-- state the aggregate was loaded in (the row is also locked FOR UPDATE by the load): zero rows
-- means the task changed under the writer, and the repository answers a conflict, never a
-- silent overwrite.
UPDATE tasks.work_items
SET    priority                  = sqlc.arg('priority'),
       state                     = sqlc.arg('state'),
       title                     = sqlc.arg('title'),
       description               = sqlc.arg('description'),
       assigned_to_membership_id = sqlc.arg('assigned_to_membership_id'),
       assigned_by_membership_id = sqlc.arg('assigned_by_membership_id'),
       due_at                    = sqlc.arg('due_at'),
       completed_at              = sqlc.arg('completed_at'),
       cancelled_at              = sqlc.arg('cancelled_at'),
       cancellation_reason       = sqlc.arg('cancellation_reason'),
       reviews                   = sqlc.arg('reviews'),
       reminded_at               = sqlc.arg('reminded_at')
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  id = sqlc.arg('id')
  AND  NOT is_deleted;

-- name: ListWorkItemsPage :many
-- Cursor (keyset) pagination on (due_at, id) DESC per ADR 0038.
-- Composite filter columns supplied as nullable params.
SELECT id, tenant_id, type, priority, state,
       title, description,
       assigned_to_membership_id, assigned_by_membership_id,
       due_at, completed_at, cancelled_at, cancellation_reason,
       batch_id, source_module, source_entity_type, source_entity_id, lead_id,
       created_at, created_by_membership_id,
       review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
FROM   tasks.work_items
WHERE  tenant_id = $1
  AND  NOT is_deleted
  AND  (sqlc.narg('state')::text    IS NULL OR state    = sqlc.narg('state')::text)
  AND  (sqlc.narg('type')::text     IS NULL OR type     = sqlc.narg('type')::text)
  AND  (sqlc.narg('priority')::text IS NULL OR priority = sqlc.narg('priority')::text)
  AND  (sqlc.narg('assignee')::uuid IS NULL OR assigned_to_membership_id = sqlc.narg('assignee')::uuid)
  AND  (sqlc.narg('self_assignees')::uuid[] IS NULL
        OR assigned_to_membership_id = ANY(sqlc.narg('self_assignees')::uuid[])
        OR assigned_by_membership_id = sqlc.narg('also_assigned_by')::uuid)
  AND  (sqlc.narg('batch_id')::uuid IS NULL OR batch_id = sqlc.narg('batch_id')::uuid)
  AND  (NOT sqlc.arg('open_only')::bool OR state IN ('pending', 'in_progress', 'in_review', 'overdue'))
  AND  (NOT sqlc.arg('without_lead')::bool OR lead_id IS NULL)
  AND  (sqlc.narg('due_before')::timestamptz IS NULL OR due_at <  sqlc.narg('due_before')::timestamptz)
  AND  (sqlc.narg('due_after')::timestamptz  IS NULL OR due_at >  sqlc.narg('due_after')::timestamptz)
  AND  (sqlc.narg('cursor_due_at')::timestamptz IS NULL OR
        (due_at, id) < (sqlc.narg('cursor_due_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY due_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListLeadWorkItemsPage :many
-- The tasks raised for ONE lead (the lead_id filter of the list, the lead-move and the web's lead page).
-- A statement of its own so the lead predicate is a plain equality served by
-- idx_tasks_work_items_tenant_lead under a custom AND a generic plan; as one more
-- "$n IS NULL OR ..." arm of the general list a generic plan could not use that index. Same keyset,
-- scope and filters as ListWorkItemsPage.
SELECT id, tenant_id, type, priority, state,
       title, description,
       assigned_to_membership_id, assigned_by_membership_id,
       due_at, completed_at, cancelled_at, cancellation_reason,
       batch_id, source_module, source_entity_type, source_entity_id, lead_id,
       created_at, created_by_membership_id,
       review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
FROM   tasks.work_items
WHERE  tenant_id = $1
  AND  lead_id = sqlc.arg('lead_id')::uuid
  AND  NOT is_deleted
  AND  (sqlc.narg('state')::text    IS NULL OR state    = sqlc.narg('state')::text)
  AND  (sqlc.narg('type')::text     IS NULL OR type     = sqlc.narg('type')::text)
  AND  (sqlc.narg('priority')::text IS NULL OR priority = sqlc.narg('priority')::text)
  AND  (sqlc.narg('assignee')::uuid IS NULL OR assigned_to_membership_id = sqlc.narg('assignee')::uuid)
  AND  (sqlc.narg('self_assignees')::uuid[] IS NULL
        OR assigned_to_membership_id = ANY(sqlc.narg('self_assignees')::uuid[])
        OR assigned_by_membership_id = sqlc.narg('also_assigned_by')::uuid)
  AND  (sqlc.narg('batch_id')::uuid IS NULL OR batch_id = sqlc.narg('batch_id')::uuid)
  AND  (NOT sqlc.arg('open_only')::bool OR state IN ('pending', 'in_progress', 'in_review', 'overdue'))
  AND  (sqlc.narg('due_before')::timestamptz IS NULL OR due_at <  sqlc.narg('due_before')::timestamptz)
  AND  (sqlc.narg('due_after')::timestamptz  IS NULL OR due_at >  sqlc.narg('due_after')::timestamptz)
  AND  (sqlc.narg('cursor_due_at')::timestamptz IS NULL OR
        (due_at, id) < (sqlc.narg('cursor_due_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY due_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListOverdueCandidates :many
-- Cross-tenant scan for the periodic overdue-scan job. The forwarder /
-- job runs under TxScopePlatform so RLS sees all tenants; the optional
-- tenant_id narg constrains to one tenant for testing.
SELECT id, tenant_id, type, priority, state,
       title, description,
       assigned_to_membership_id, assigned_by_membership_id,
       due_at, completed_at, cancelled_at, cancellation_reason,
       batch_id, source_module, source_entity_type, source_entity_id, lead_id,
       created_at, created_by_membership_id,
       review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
FROM   tasks.work_items
WHERE  NOT is_deleted
  AND  state IN ('pending', 'in_progress')
  AND  due_at < sqlc.arg('as_of')::timestamptz
  AND  (sqlc.narg('tenant_id')::uuid IS NULL OR tenant_id = sqlc.narg('tenant_id')::uuid)
ORDER  BY due_at ASC
LIMIT  sqlc.arg('row_limit')::int;


-- name: CountOpenByAssignee :many
-- The open tasks one member holds, by state: the tasks half of the handover summary (ADR 0076).
SELECT state, COUNT(*)::int AS n
FROM   tasks.work_items
WHERE  tenant_id = $1
  AND  NOT is_deleted
  AND  assigned_to_membership_id = $2
  AND  state IN ('pending', 'in_progress', 'in_review', 'overdue')
GROUP  BY state;

-- name: DashboardCounts :one
-- Single-query CTE produces the BRD §6.8 dashboard counts:
--   today           — open tasks due on the same UTC day as as_of
--   upcoming        — open tasks due after as_of's UTC day
--   overdue         — tasks in StateOverdue
--   completed_today — tasks completed on the same UTC day as as_of
--   total_pending   — tasks in StatePending
--   total_in_progress — tasks in StateInProgress
--
-- visible_membership_ids is an optional uuid[] — when non-NULL the
-- counts span only those memberships plus the work items also_assigned_by
-- made (the same rule as the list, ADR 0076 V8); when NULL the counts
-- span every membership in the tenant.
WITH scoped AS (
    SELECT state, due_at, completed_at, assigned_to_membership_id
    FROM   tasks.work_items
    WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
      AND  NOT is_deleted
      AND  (sqlc.narg('visible_membership_ids')::uuid[] IS NULL
            OR assigned_to_membership_id = ANY(sqlc.narg('visible_membership_ids')::uuid[])
            OR assigned_by_membership_id = sqlc.narg('also_assigned_by')::uuid)
)
SELECT
    COUNT(*) FILTER (
        WHERE state IN ('pending', 'in_progress', 'in_review')
          AND date_trunc('day', due_at AT TIME ZONE 'UTC')
              = date_trunc('day', sqlc.arg('as_of')::timestamptz AT TIME ZONE 'UTC')
    ) AS today,
    COUNT(*) FILTER (
        WHERE state IN ('pending', 'in_progress', 'in_review')
          AND date_trunc('day', due_at AT TIME ZONE 'UTC')
              > date_trunc('day', sqlc.arg('as_of')::timestamptz AT TIME ZONE 'UTC')
    ) AS upcoming,
    COUNT(*) FILTER (WHERE state = 'overdue') AS overdue,
    COUNT(*) FILTER (
        WHERE state = 'completed'
          AND completed_at IS NOT NULL
          AND date_trunc('day', completed_at AT TIME ZONE 'UTC')
              = date_trunc('day', sqlc.arg('as_of')::timestamptz AT TIME ZONE 'UTC')
    ) AS completed_today,
    COUNT(*) FILTER (WHERE state = 'pending') AS total_pending,
    COUNT(*) FILTER (WHERE state = 'in_progress') AS total_in_progress
FROM scoped;

-- BEGIN generated by internal/tasks/adapters/worksqlgen (go generate ./internal/tasks/adapters, then go tool sqlc generate)
-- name: WalkCompanyWorkItemsByDueBatch :batchmany
-- Tasks of the company, earliest due first.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_at)::timestamptz AS due_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz)
             AND    due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)
                 AND    (due_at, id) > (c.due_at, c.id)
                 ORDER  BY due_at ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz)
             AND    due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)
                 AND    (due_at, id) > (w.due_at, w.id)
                 ORDER  BY due_at ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkCompanyWorkItemsByCreatedBatch :batchmany
-- Tasks of the company, newest first.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_at)::timestamptz AS created_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
                 AND    (created_at, id) < (c.created_at, c.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
                 AND    (created_at, id) < (w.created_at, w.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkCompanyWorkItemsByPriorityBatch :batchmany
-- Tasks of the company, highest priority first, then latest due.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_rank)::bigint AS priority_rank, sqlc.arg(cursor_at)::timestamptz AS due_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
                 AND    (priority_rank, due_at, id) < (c.priority_rank, c.due_at, c.id)
                 ORDER  BY priority_rank DESC, due_at DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
                 AND    (priority_rank, due_at, id) < (w.priority_rank, w.due_at, w.id)
                 ORDER  BY priority_rank DESC, due_at DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkAssigneeWorkItemsByDueBatch :batchmany
-- Tasks of one assignee, earliest due first.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_at)::timestamptz AS due_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_to_membership_id = sqlc.arg(arm_id)::uuid
             AND    priority_rank > 0
             AND    due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz)
             AND    due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)
                 AND    (due_at, id) > (c.due_at, c.id)
                 ORDER  BY due_at ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_to_membership_id = sqlc.arg(arm_id)::uuid
             AND    priority_rank > 0
             AND    due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz)
             AND    due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)
                 AND    (due_at, id) > (w.due_at, w.id)
                 ORDER  BY due_at ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkAssigneeWorkItemsByCreatedBatch :batchmany
-- Tasks of one assignee, newest first.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_at)::timestamptz AS created_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_to_membership_id = sqlc.arg(arm_id)::uuid
             AND    priority_rank > 0
                 AND    (created_at, id) < (c.created_at, c.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_to_membership_id = sqlc.arg(arm_id)::uuid
             AND    priority_rank > 0
                 AND    (created_at, id) < (w.created_at, w.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkAssigneeWorkItemsByPriorityBatch :batchmany
-- Tasks of one assignee, highest priority first, then latest due.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_rank)::bigint AS priority_rank, sqlc.arg(cursor_at)::timestamptz AS due_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_to_membership_id = sqlc.arg(arm_id)::uuid
             AND    priority_rank > 0
                 AND    (priority_rank, due_at, id) < (c.priority_rank, c.due_at, c.id)
                 ORDER  BY priority_rank DESC, due_at DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_to_membership_id = sqlc.arg(arm_id)::uuid
             AND    priority_rank > 0
                 AND    (priority_rank, due_at, id) < (w.priority_rank, w.due_at, w.id)
                 ORDER  BY priority_rank DESC, due_at DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkAssignerWorkItemsByDueBatch :batchmany
-- Tasks of what one member assigned, earliest due first.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_at)::timestamptz AS due_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_by_membership_id = sqlc.arg(arm_id)::uuid
             AND    due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz)
             AND    due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)
                 AND    (due_at, id) > (c.due_at, c.id)
                 ORDER  BY due_at ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_by_membership_id = sqlc.arg(arm_id)::uuid
             AND    due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz)
             AND    due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)
                 AND    (due_at, id) > (w.due_at, w.id)
                 ORDER  BY due_at ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkAssignerWorkItemsByCreatedBatch :batchmany
-- Tasks of what one member assigned, newest first.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_at)::timestamptz AS created_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_by_membership_id = sqlc.arg(arm_id)::uuid
                 AND    (created_at, id) < (c.created_at, c.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_by_membership_id = sqlc.arg(arm_id)::uuid
                 AND    (created_at, id) < (w.created_at, w.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkAssignerWorkItemsByPriorityBatch :batchmany
-- Tasks of what one member assigned, highest priority first, then latest due.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_rank)::bigint AS priority_rank, sqlc.arg(cursor_at)::timestamptz AS due_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_by_membership_id = sqlc.arg(arm_id)::uuid
                 AND    (priority_rank, due_at, id) < (c.priority_rank, c.due_at, c.id)
                 ORDER  BY priority_rank DESC, due_at DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    assigned_by_membership_id = sqlc.arg(arm_id)::uuid
                 AND    (priority_rank, due_at, id) < (w.priority_rank, w.due_at, w.id)
                 ORDER  BY priority_rank DESC, due_at DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkLeadWorkItemsByDueBatch :batchmany
-- Tasks of one customer, earliest due first.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_at)::timestamptz AS due_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    lead_id = sqlc.arg(arm_id)::uuid
             AND    due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz)
             AND    due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)
                 AND    (due_at, id) > (c.due_at, c.id)
                 ORDER  BY due_at ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    lead_id = sqlc.arg(arm_id)::uuid
             AND    due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz)
             AND    due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)
                 AND    (due_at, id) > (w.due_at, w.id)
                 ORDER  BY due_at ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkLeadWorkItemsByCreatedBatch :batchmany
-- Tasks of one customer, newest first.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_at)::timestamptz AS created_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    lead_id = sqlc.arg(arm_id)::uuid
                 AND    (created_at, id) < (c.created_at, c.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    lead_id = sqlc.arg(arm_id)::uuid
                 AND    (created_at, id) < (w.created_at, w.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkLeadWorkItemsByPriorityBatch :batchmany
-- Tasks of one customer, highest priority first, then latest due.
WITH RECURSIVE walk AS (
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_rank)::bigint AS priority_rank, sqlc.arg(cursor_at)::timestamptz AS due_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    lead_id = sqlc.arg(arm_id)::uuid
                 AND    (priority_rank, due_at, id) < (c.priority_rank, c.due_at, c.id)
                 ORDER  BY priority_rank DESC, due_at DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.tenant_id, x.type, x.priority, x.priority_rank, x.state, x.title, x.description, x.assigned_to_membership_id, x.assigned_by_membership_id, x.due_at, x.completed_at, x.cancelled_at, x.cancellation_reason, x.batch_id, x.source_module, x.source_entity_type, x.source_entity_id, x.lead_id, x.created_at, x.created_by_membership_id, x.review_required, x.reviewer_membership_id, x.reviews, x.remind_before_minutes, x.reminded_at, x.series_id, x.series_occurrence_date, x.version, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(states)::text[]) = 0 OR s.state = ANY(sqlc.arg(states)::text[]))
            AND (cardinality(sqlc.arg(types)::text[]) = 0 OR s.type = ANY(sqlc.arg(types)::text[]))
            AND (cardinality(sqlc.arg(priorities)::text[]) = 0 OR s.priority = ANY(sqlc.arg(priorities)::text[]))
            AND (cardinality(sqlc.arg(assignees)::uuid[]) = 0 OR s.assigned_to_membership_id = ANY(sqlc.arg(assignees)::uuid[]))
            AND (NOT sqlc.arg(restricted)::boolean OR s.assigned_to_membership_id = ANY(sqlc.arg(scope_members)::uuid[])
                 OR s.assigned_by_membership_id = sqlc.narg(also_by)::uuid)
            AND (sqlc.narg(batch_id)::uuid IS NULL OR s.batch_id = sqlc.narg(batch_id)::uuid)
            AND (sqlc.narg(reviewer)::uuid IS NULL OR s.reviewer_membership_id = sqlc.narg(reviewer)::uuid)
            AND NOT (s.assigned_to_membership_id = ANY(sqlc.arg(skip_members)::uuid[]))
            AND s.due_at >= coalesce(sqlc.narg(from_at)::timestamptz, '-infinity'::timestamptz) AND s.due_at < coalesce(sqlc.narg(to_at)::timestamptz, 'infinity'::timestamptz)), false)::boolean AS matched
             FROM (
                 SELECT id, tenant_id, type, priority, priority_rank, state, title, description, assigned_to_membership_id, assigned_by_membership_id, due_at, completed_at, cancelled_at, cancellation_reason, batch_id, source_module, source_entity_type, source_entity_id, lead_id, created_at, created_by_membership_id, review_required, reviewer_membership_id, reviews, remind_before_minutes, reminded_at, series_id, series_occurrence_date, version
                 FROM   tasks.work_items
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid AND NOT is_deleted
             AND    lead_id = sqlc.arg(arm_id)::uuid
                 AND    (priority_rank, due_at, id) < (w.priority_rank, w.due_at, w.id)
                 ORDER  BY priority_rank DESC, due_at DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.tenant_id, t.type, t.priority, t.priority_rank, t.state, t.title, t.description, t.assigned_to_membership_id, t.assigned_by_membership_id, t.due_at, t.completed_at, t.cancelled_at, t.cancellation_reason, t.batch_id, t.source_module, t.source_entity_type, t.source_entity_id, t.lead_id, t.created_at, t.created_by_membership_id, t.review_required, t.reviewer_membership_id, t.reviews, t.remind_before_minutes, t.reminded_at, t.series_id, t.series_occurrence_date, t.version,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));
-- END generated
