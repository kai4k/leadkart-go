---
name: add-migration
description: Add or change a database migration in leadkart-go. Use whenever a task needs a schema change — a new table, a column, an index, a constraint, a backfill, or a new sqlc query that reads or writes a changed column. Owns the full chain so no step is skipped: goose file, SQL, sqlc regenerate, generated-shape check, arch gate.
---

# add-migration — schema change, end to end

A schema change in this repo touches four things, and the failure mode is
always the same: the SQL lands, the generated code does not, and the build
breaks in a way that looks unrelated. This skill runs the chain in order.

## The chain

1. **Generate the goose file.** Never hand-name it.
   ```bash
   task migrate:new -- <name>
   ```
   The version prefix is a timestamp; goose orders by it. Two people
   creating a migration in the same second is the one collision the
   timestamp does not prevent — if the new file's version equals an
   existing one, regenerate.

2. **Write the SQL.** `migrations/*.sql`, always both `-- +goose Up` and
   `-- +goose Down`. A migration with no working `Down` is a finding.
   - An index added to or dropped from an existing table is `CONCURRENTLY`, alone
     in a `-- +goose NO TRANSACTION` migration, each section doing `DROP INDEX
     CONCURRENTLY IF EXISTS` before `CREATE INDEX CONCURRENTLY` (no `IF NOT
     EXISTS`).
   - `-- +goose StatementBegin` / `-- +goose StatementEnd` around any
     statement goose's naive splitter would cut — function bodies,
     dollar-quoted blocks, multi-statement DO blocks.
   - RLS: a new tenant-plane table needs `ENABLE ROW LEVEL SECURITY` and
     its policy **in the same migration**. A table that ships without its
     policy is a live tenant-isolation hole.
   - `NOT NULL` on an existing table needs a default or a backfill first;
     pre-launch there are no backfills, so a new `NOT NULL` column belongs
     in the `CREATE TABLE`, not an `ALTER`.

3. **Update the sqlc source.** Queries live in
   `internal/<module>/adapters/sql/*.sql` — hand-written, the source of
   truth. `sqlc.yaml` maps each module: `queries:` is the `adapters/sql`
   dir, `schema:` is `migrations`, `out:` is `internal/<module>/adapters/db`.

4. **Regenerate.** One command for the whole repo:
   ```bash
   task sqlc:check
   ```
   It runs `go tool sqlc generate` (the generator pinned in `go.mod` — not
   whatever `sqlc` is on PATH) and then `git diff --exit-code` on
   `internal/*/adapters/db/*.go`, so stale or hand-edited generated code
   fails here. `task generate` runs every codegen in the repo if you also
   need mocks.
   **`internal/*/adapters/db/` is generated output.** A PreToolUse hook
   refuses edits there, and so should you: fix `adapters/sql` or
   `migrations` and regenerate.

5. **Verify the generated shape.** Do not assume. Read the generated
   struct for the changed column and check the Go type is the one the
   domain expects — sqlc maps `NULL`-able columns to pointer or
   `pgtype.*`, and that difference propagates into every handler that
   consumes it.

6. **Prove it.** Run the gate before claiming green (`verify-green`):
   ```bash
   task test:arch
   go build ./...
   ```
   Then the module's own integration test against the shared test
   Postgres.

## Rules this repo holds

- **A migration is append-only once it is on `main`.** Editing an applied
  migration breaks every deployed database. A PreToolUse hook refuses it.
  Change your mind → new migration.
- **No cross-module transactions.** A migration that wants to write two
  modules' schemas at once is a design problem, not a migration problem.
  Each module owns its schema.
- **No cross-schema joins.** A new query that joins another module's
  schema is refused by the architecture suite — read through a bound
  query handler instead (ADR 0085).
- **`SET LOCAL` / `set_config` for tenant context**, never a session-level
  setting; RLS depends on tx-local scope.

## When the change is a sqlc query only

If no column moved — a new query over existing tables — skip 1, 2, and 5's
kernel: add the query to `adapters/sql`, regenerate, and check the
generated method signature. The gate still runs.
