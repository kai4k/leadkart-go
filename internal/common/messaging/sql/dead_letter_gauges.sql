-- The dead-letter gauge's one read (dead_letter_gauges.go, embedded): per handler, the dead letters of the
-- window (since $1) that no replay took. It walks idx_dead_letter_time from the window's start and, per
-- dead letter, probes the replay's unique key (dead_letter_replay_dead_letter_id_key), so it reads the
-- window, never the history of either table. The replay check is a correlated scalar subquery, not NOT
-- EXISTS: an anti-join is costed on the window's estimated size, which a generic plan cannot know ($1
-- unknown, a third of the table), and would then hash the whole replay table; the scalar subquery is one
-- key probe per dead letter of the window whatever the estimate (dead_letter_id is UNIQUE, so it yields
-- at most one row). The two arrays come from one aggregation pass, so their orders agree.

-- name: CountUnreplayedDeadLetters :one
SELECT coalesce(array_agg(s.handler_name), '{}')::text[] AS handlers,
       coalesce(array_agg(s.n), '{}')::bigint[]          AS counts
FROM (
    SELECT d.handler_name, count(*) AS n
    FROM   common.dead_letter d
    WHERE  d.dead_lettered_at >= $1
    AND    (SELECT r.dead_letter_id FROM common.dead_letter_replay r WHERE r.dead_letter_id = d.id) IS NULL
    GROUP  BY d.handler_name
) s;
