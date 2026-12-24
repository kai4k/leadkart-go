# Host, Postgres and uptime

Set-up in the Grafana Cloud stack (region prod-ap-south-1, India), once a host exists:

- Set the logs retention to 180 days in the stack settings (CERT-In).
- Synthetic Monitoring: an HTTP GET of `https://<the site>/healthz` every 60 s from Mumbai, job name `leadkart-healthz`, valid on status 200. `UptimeProbeFailing` fires when 2 of 3 probes fail.
- Load the metric rules with `mimirtool rules load docker/observability/alerts/*.rules.yaml` and the log rules with `lokitool rules load docker/observability/loki/*.rules.yaml`, and route `severity: page` to the phone.
- Host env file: `GRAFANA_OTLP_ENDPOINT` (the stack's OTLP gateway URL), `GRAFANA_OTLP_AUTH` (base64 of `instanceID:token`), `POSTGRES_MONITOR_PASSWORD`.

## Symptoms

- `UptimeProbeFailing`, `HostDiskFull`, `HostMemory`, `HostCpu`.
- `PostgresDown`, `PostgresConnections`, `PostgresDeadlocks`.

## Check

`docker compose -f docker/compose.prod.yml --env-file /etc/leadkart/.env ps`, then `df -h`, `docker stats --no-stream`, and `... logs --tail=200 postgres caddy web`.

## Fix

Disk: remove old images (`docker image prune`) and find what grew; never delete the Postgres volume. A stopped service: `... up -d <service>`. Connections or deadlocks: see `pg_stat_activity` and the Postgres log for the statements.

## Verify

`curl -fsS https://<the site>/healthz` answers 200 and the alert clears.

## Tell

Tell customers about any outage they could have seen.
