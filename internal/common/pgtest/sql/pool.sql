-- name: SessionSettings :one
-- the planner switches and the tenant a pooled connection must not carry from one test to the next
SELECT current_setting('enable_bitmapscan')::text AS bitmap_scan,
       current_setting('plan_cache_mode')::text AS plan_cache_mode,
       coalesce(current_setting('app.tenant_id', true), '')::text AS tenant;
