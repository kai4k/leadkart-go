# Errors from the web app

The web app writes JSON log lines; the api and worker send theirs over OTLP.

## Symptoms

- `BffErrors`: more than 5 `level="error"` lines from the web app in 5 minutes.

## Check

In Grafana, `{service_name="web"} | json | level="error"`, then the api logs and traces for the same time.

## Fix

Fix what the lines name. After a bad release, redeploy the previous one.

## Verify

No new error lines for 10 minutes.

## Tell

Tell customers if pages failed for them.
