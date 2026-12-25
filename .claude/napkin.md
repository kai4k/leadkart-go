
## 2026-12-23 gotchas (lint + gates)
- Run golangci-lint v2.12.2 locally before pushing: `GOTOOLCHAIN=go1.26.12 GOFLAGS= go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.12.2` (from /tmp), then `golangci-lint run --timeout=10m`. Lint ignores the `integration` tag, so helpers used only by tagged tests need their own `//go:build integration`.
- `hosttest.WaitFor` polls up to 60s: full-suite load made 15s flake; passing runs return at once.
- After adding/removing arch gate opt-outs run `go run ./scripts/archrelaxations -w` to resync KNOWN_VIOLATIONS.md.
- No test starts a container (`TestArch_NoContainersFromGo`). Run `task testdb:up`; never add testcontainers or `docker run`.
