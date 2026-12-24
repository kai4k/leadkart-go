# Worker down, outbox backlog, failed jobs

The worker delivers the outbox, runs the background jobs and the replay job.

## Symptoms

- `WorkerDown`: no `leadkart_saga_stalled` series for 5 minutes (only the worker reports it). The collector or its export being down looks the same, and then `PostgresDown` fires too.
- `OutboxBacklog`: the oldest unacknowledged outbox row is older than 5 minutes.
- `RiverJobDiscarded`: a job ran out of attempts.

## Check

`docker compose -f docker/compose.prod.yml --env-file /etc/leadkart/.env ps` and `... logs --tail=200 worker`. For a discarded job, as the owner role: `SELECT kind, attempt, errors[array_length(errors, 1)], finalized_at FROM river_job WHERE state = 'discarded' ORDER BY finalized_at DESC LIMIT 20;`. If only telemetry is missing: `... logs otel-collector`.

## Fix

Restart what is down: `docker compose -f docker/compose.prod.yml --env-file /etc/leadkart/.env up -d worker`. A worker that fails at boot after a deploy: redeploy the previous release. Fix the cause of a discarded job before retrying it.

## Verify

The alert clears within 10 minutes and the backlog age falls to 0.

## Tell

Tell customers only if the backlog was long enough for them to see missing invoices, tasks or notifications.
