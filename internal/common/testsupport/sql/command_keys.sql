-- The command-key tests stand zz_fail_targets in for a business table the application role writes.

-- name: GrantFailTargets :exec
GRANT SELECT, INSERT ON public.zz_fail_targets TO PUBLIC;

-- name: CountFailTargets :one
SELECT count(*) FROM public.zz_fail_targets WHERE target_id = @target_id;

-- name: ForgetCommandReplays :exec
-- What the replay cache's 24 h expiry does.
DELETE FROM common.command_idempotency;
