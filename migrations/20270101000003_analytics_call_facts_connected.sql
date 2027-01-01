-- A call fact says whether the person was reached, not which outcome was logged: CRM decides and sends it
-- on crm.call_logged.v1. Facts recorded before that hold the outcome; this rewrites them once, with the
-- outcomes that counted as connected then.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- facts has no UPDATE policy, so the owner steps out of FORCE RLS for the one rewrite.
ALTER TABLE analytics.facts NO FORCE ROW LEVEL SECURITY;
UPDATE analytics.facts
SET detail = CASE WHEN detail IN ('connected', 'interested', 'not_interested', 'callback_requested', 'converted')
                  THEN 'connected' ELSE '' END
WHERE kind = 'call';
ALTER TABLE analytics.facts FORCE ROW LEVEL SECURITY;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- The logged outcome is not kept on the fact; a connected call stays 'connected', which the old code counts.
SELECT 1;
-- +goose StatementEnd
