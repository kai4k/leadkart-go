# Worker down

The worker delivers events (the outbox), runs their handlers and runs the River background jobs. The api keeps
accepting work without it, so **nothing is lost, only late**: stock effects of orders and goods receipts,
dispatch steps, inbox notifications, imports, exports, documents and the scheduled clean-ups.

## Symptoms

Pending states that do not clear; `dc ps` shows `leadkart-worker` unhealthy or restarting; the api logged a WARN
about the outbox when it last started.

## Check

```sh
dc ps worker
dc logs --since 30m worker
db <<'SQL'
-- seconds the oldest undelivered event has waited; above 300 the worker is down or stuck
SELECT COALESCE(EXTRACT(EPOCH FROM (now() - min(created_at))), 0)::int FROM common.outbox WHERE NOT acked;
-- background jobs that gave up
SELECT id, kind, attempt, finalized_at, errors[array_upper(errors, 1)] ->> 'error'
FROM public.river_job WHERE state = 'discarded' ORDER BY finalized_at DESC LIMIT 20;
SQL
```

A worker that cannot start says why in its log: a missing privilege ([grants-repair.md](grants-repair.md)), Redis,
the object store, or a missing setting. After a healthy start it logs `outbox forwarder starting`,
`subscriber router starting` and `river client starting`.

## Fix

1. Cure what the log names. Then `dc restart worker`, or `dc up -d worker` if a setting in `/etc/leadkart/.env`
   changed (a restart does not re-read it).
2. If it broke with a release, deploy the previous `LEADKART_RELEASE`. There is no rollback script, and an older
   image may not suit a newer database schema.
3. A discarded job has **no retry tool** in this repository. A periodic job runs again at its next turn. For a
   one-off job, fix the cause and ask the person to repeat the action. Do not edit `river_job` by hand.
4. Events that reached their handlers and failed are dead letters: [dead-letters.md](dead-letters.md).

## Verify

The first query returns a small number and falls, `dc ps worker` says healthy, and the stuck item moves.

## Tell

Only if people saw it: "Between <time> and <time> (IST) some updates were delayed. Nothing was lost; please check
before entering anything a second time."
