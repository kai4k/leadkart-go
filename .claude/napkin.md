
## 2026-12-23 gotchas (lint + gates)
- Run golangci-lint v2.16.0 locally before pushing: `GOFLAGS= go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0` (from /tmp), then `golangci-lint run --timeout=10m`. Lint ignores the `integration` tag, so helpers used only by tagged tests need their own `//go:build integration`.
- `hosttest.WaitFor` polls up to 60s: full-suite load made 15s flake; passing runs return at once.
- After adding/removing arch gate opt-outs run `go run ./scripts/archrelaxations -w` to resync KNOWN_VIOLATIONS.md.
- No test starts a container (`TestArch_NoContainersFromGo`). Run `task testdb:up`; never add testcontainers or `docker run`.
- Postgres 18+ images keep data under `/var/lib/postgresql`: mount volumes there, not `/var/lib/postgresql/data`. A volume made by 17 cannot be reused.
- `leadkart-testdb` runs with autovacuum off, CI does not: a query plan test can pass locally and fail in CI. `VACUUM` the seeded table in the test to reproduce (PostgreSQL 19 also skip-scans indexes whose leading column is not fully bound).
- Never build the `caddy` Docker target on a laptop (a bare `docker build` of docker/Dockerfile builds it, as the last stage): CI builds and tests it. To check other images, name `--target` and remove the image afterwards.
