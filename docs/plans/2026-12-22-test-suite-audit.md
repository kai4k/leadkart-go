# Test Suite Audit — `leadkart-go`

Date: 2026-12-22
Branch: `test/shared-test-postgres`
Status: **read-only audit.** No files were changed to produce this document.
Scope: all test layers in `leadkart-go` — unit, ports, integration, E2E, architecture.

This audit was written at the request of the branch author. Its counts were measured
from the working tree; its CI durations are estimates read from the workflow and
Taskfile, because no timing data exists in the repo (the only artifact is a stale
`junit-architecture.xml` from 2026-05-25).

---

## 1. Where things stand

**claude-mem holds no prior decisions.** No memory store exists on this machine. The
worker daemon never launched: Bun is absent from `PATH` and `~/.bun/bin`, seven failed
spawns are logged in `~/.claude-mem/logs/runner-errors.log` between 2026-12-21T13:35
and 2026-12-21T19:49, and `~/.claude-mem/state/` contains only telemetry spool files.
Any decision expected to be there was never persisted.

The de-facto decision record is therefore `docs/plans/2026-12-21-e2e-reclassification.md`.

**Git state.** The working tree is dirty: 36 files changed (~502 insertions / 498
deletions), split between staged renames (`*_e2e_test.go` → `*_wiring_test.go` /
`*_safety_test.go`, 8 files) and unstaged edits. Untracked: `internal/common/faketest/`,
`scripts/testlist/`, `scripts/testslices/`, `cmd/api/known_device_wiring_test.go`, the
plan doc itself. `scripts/testshard/main_test.go` is deleted. Recent commits carry the
real work: `0abc0070` (one Postgres per binary), `720fc837` / `aa773b93` (raw-SQL gate
widened to test-helper packages), `65a71438` / `53cbfac2` (fixtures through shipped
queries).

**Scale.** 1944 test files, 8089 test funcs — 6964 `Test`, 701 `TestE2E_`, 411
`TestArch_`, 10 `TestMeta_`, 3 fuzz/benchmark.

**Denominators used below.** 3906 Go files (1962 production / 1944 test), 366 internal
packages, 134 distinct tables, 320 migrations, 347 OpenAPI paths, 189 `*_pg.go`, 83
aggregate domain dirs, 60 list handlers, 336 handlers.

---

## 2. Unit layer

802 files / 4401 funcs. The layer is in good shape and that is itself the finding: there
is no systemic rot to fix.

- **Zero DB-coupled unit tests.** All ~375 DB-backed tests carry `//go:build integration`.
- **Zero mock-generation tooling.** No brittle generated mocks to unwind.
- **Zero unannotated `time.Sleep`** — the arch suite fails them.

| module | files | funcs | dominant issue |
|---|---|---|---|
| identity | 235 | 1437 | reporting-tree + password policy proven only via real SQL |
| orders | 119 | 608 | hand-rolled fixtures |
| inventory | 76 | 379 | minor: exact call-count assertions |
| purchase | 71 | 373 | hand-rolled fixtures |
| crm | 58 | 347 | `+919876543210` retyped ~15× in 6 files |
| platform | 41 | 225 | hand-rolled fixtures |
| tasks / documents / imports / notifications | 43 | 218 | clean |
| home / dispatch / companysettings | 38 | 183 | exact call-count assertions |
| common (pure) | 121 | 631 | ~10 exported helpers with zero test refs |

### The fixture problem

`internal/common/faketest` (gofakeit + per-test UUIDv7 token) exists and works, but is
adopted in **exactly one file**: `cmd/api/cross_tenant_e2e_test.go`. Of 258 `cmd/api`
test files, **3** use `gen.*` and **164 still hand-roll PII literals**. The plan's claim
that every fixture value now comes from `faketest` is not true of the tree.

### Verified correctness findings

These three were confirmed by reading the source, not relayed from a subagent:

1. `internal/common/money/money.go:113-117` — `abs := -minor` overflows for
   `math.MinInt64` (the value stays negative), then `groupINR` groups the sign into the
   digits. Output is garbled. No test covers it; tests stop at −100 and −12345678.
2. `internal/common/money/money.go:192` — `v := major*100 + minor` overflows silently,
   with no guard and no test.
3. ~~`internal/common/commercepolicy/gstrate.go` — `GSTRateCode`, `StatutoryGSTLabel`,
   `SortGSTRates`, `SameRate` have **zero test references repo-wide** (grep: 0 hits).~~
   **Corrected 2026-12-22 (Wave 1):** half right. The grep counted direct references to the
   four identifiers, and two of them (`GSTRateCode`, `SameRate`) have no call site in a
   test because they are reached *through* the exported entry points `policy_test.go`
   already covers — `TestCheckGSTRate` and `TestValidate_RejectsDuplicateGSTRates`. So the
   rate validation was never uncovered; grepping for the helper name missed it. The other
   two (`StatutoryGSTLabel`, `SortGSTRates`) plus `GSTSlabsBps`'s copy contract genuinely
   had no test, and Wave 1 added `gstrate_test.go` to pin them. The functions still drive
   the GST code and label printed on documents, and `GSTRateCode` is still used for
   validation at `gstrate.go:119` and in
   `commercesettings/settings.go:436 statutoryGSTRates()` — that part is unchanged.

---

## 3. Integration / infra layer

The intended design is sound: `internal/common/pgtest` runs one Postgres per test
binary, builds a hash-named migrated template, clones it per test with
`CREATE DATABASE … TEMPLATE`, and serialises with advisory locks 7038 (build) / 7039
(template) / 7040 (run).

At the time of the audit the problem was that **CI never used it**. That is no longer
true: **updated 2026-12-22 (Wave 1)** — every integration matrix job now starts
`docker/compose.testdb.yml` and points `LK_TEST_DATABASE_URL` at it
(`.github/workflows/_go-test.yml`, `needs-postgres: true` in the `integration` job of
`ci.yml`), so each shard job runs one server and one migrated template for all the
binaries it executes, instead of a container and a 320-migration replay per binary.

| | Postgres boots | full migration runs (× 320 files) |
|---|---|---|
| Local `task test:int` (permanent server) | 1 + ~7 throwaways | ~28 |
| CI matrix, as audited | **~34** | **~61** |
| CI matrix, after Wave 1 (estimated) | 28 server jobs + the `common` throwaways | 28 templates + `common`'s |

Every CI number in this section is read from the workflow, not measured on a runner.

### Findings, with their real status

- **`internal/common/pg` boots its own container across 47 files** and re-applies all 320
  migrations ~27×. This is **deliberate and documented**, not a defect:
  `testmain_integration_test.go:16` explains that these tests alter cluster-wide roles
  and grants, which every database on a server shares. It is a justified cost with a
  real price tag.
- **identity runs 3 separate `pgtest` TestMains in one package** → 3 containers and 3
  template builds where one would serve.
- **documents** boots Gotenberg + 2 MinIO containers for 3 tests.
- **Docker is needed for more than Postgres, in two shards.** `common` and `documents` are
  the two that keep `needs-docker` for a container that is not Postgres: `common` for the
  cluster-wide role tests above, `documents` for the Gotenberg and object-store
  containers. The other shards need Docker only to start the Postgres server itself, so a
  shard-level `services:` Postgres would leave exactly these two still starting their own
  containers. `documents` is one shard for both images: `gotenberg_integration_test.go`
  (`gotenberg/gotenberg:8-chromium`) and
  `objectstore_s3_integration_test.go` (`cgr.dev/chainguard/minio`). **Corrected
  2026-12-22 (Wave 1):** an earlier read of this list counted one such shard.
- **`TruncateAll` and `t.Parallel()` no longer coexist unguarded.** Wave 1 added
  `pgtest.requireSerial`, called at the top of `TruncateAll` and `GiveBack`: it probes the
  testing package's own refusal and fails the calling test when the test, or any test
  containing it, runs in parallel. The published `GiveBack` doc comment now says the
  refusal is executable, not a convention.
- **~661 `CREATE DATABASE … TEMPLATE` + DROP** per `cmd/api` run (186 of 258 files call
  `newE2EFixture`).
- **Latent race, not a present bug.** `TruncateAll` and `t.Parallel()` coexist in the
  crm / identity / inventory / platform fixture files, and `GiveBack` runs
  `VACUUM FULL ANALYZE` (ACCESS EXCLUSIVE) in cleanup. Both are guarded by documented
  convention only — `pgtest/giveback.go:40` says "give back only from serial tests" —
  and **nothing in the harness enforces it**. One added `t.Parallel()` away from a real
  race. (Wave 1 closed this with `pgtest.requireSerial`, below.)
- **Corrected 2026-12-22 (Wave 1): plan gates failed only when the run was
  concurrent.** `crm`, `dispatch` and `identity` reported the wrong index under a
  shared server with several packages in flight (`crm` expected
  `idx_crm_leads_tenant_assignee`, planned `idx_crm_leads_tenant_assignee_created`;
  `identity` expected `idx_roles_tenant`, planned `idx_roles_tenant_name_lookup`),
  and passed alone. The tables the gates share held 17× their live rows:
  `crm.crm_leads` measured 83 MB / 10,179 pages against 3,040 rows under contention,
  against 1.5 MB / 189 pages in the solo run, and `VACUUM FULL` could not shrink it
  back. Cause: a pooled connection released inside a transaction. pgx does not roll
  back on a cancelled context and `pgxpool.Release` does not roll back either, so
  `defer tx.Rollback(ctx)` with the test's deadline already passed returned the
  connection to the pool mid-transaction; `RESET ALL` then succeeded *inside* it (no
  existing guard could see the leak), and every later `Begin` on that connection joined
  the old transaction instead of starting one, holding a snapshot that kept every
  deleted row visible and every page unreclaimable. Fixed at the release
  (`pgtest.resetSession` rolls back a connection whose `TxStatus` is not idle before it
  resets it) and covered by
  `TestPool_HandsAConnectionLeftInATransactionBackWithoutIt`. A `TRUNCATE` start half in
  `GiveBack` was tried and rejected: `lead_owners_integration_test.go:27` seeds its rows
  *before* calling `GiveBack`, so truncating on entry would delete that test's own seed.

---

## 4. E2E layer

700 of the 701 `TestE2E_` funcs live in `cmd/api`.

| module | funcs | true E2E | → ports | → unit | → wiring (stays) |
|---|---|---|---|---|---|
| identity | 300 | 166 | 87 | 1 | 46 |
| orders | 102 | 33 | 67 | 0 | 2 |
| platform | 80 | 29 | 43 | 0 | 8 |
| purchase | 58 | 21 | 36 | 1 | 0 |
| shared | 34 | 0 | 25 | 0 | 9 |
| dispatch | 27 | 21 | 5 | 0 | 1 |
| inventory | 25 | 7 | 12 | 0 | 6 |
| crm / documents / audit / other | 74 | 39 | 33 | 0 | 2 |
| **total** | **700** | **316** | **308** | **2** | **74** |

**310 funcs move out**, against the plan's estimate of 263.

**The moves are not a wall-time win.** The ~28-minute runtime is dominated by wait-heavy
journeys that *stay*: `dispatch_saga` (17 tests, 28 waits), `orders_credit`,
`orders_cancel_money`, and the forwarder/replica files. The 308 ports funcs are cheap
per test. The reclassification cuts test count by ~44% but far less of the clock. Frame
it as a maintenance and honesty win, not a performance one.

### Naming honesty fails the plan's own check

The plan asserts every remaining `*_e2e_test.go` holds at least one `TestE2E_` func.
Independently counted, **18 files violate it**: the 11 `authority_attacks_*` files
(which use `TestAttack_`), `http_flow` (`TestHTTPFlow_`), `impersonation_store_pg`
(`TestImpersonationStorePG_`), `import_conformance`, `security_stamp_invalidation`,
`task_members_states`, plus 3 helper-only files with no tests at all. Three reverse
cases exist too, most notably `TestE2E_Overrides_DuplicateRevoked…` inside
`membership_row_lock_safety_test.go` — a ports-shape test in a safety file. One stray
mislabel sits outside `cmd/api`: `TestE2E_LoginThenRequirePermissionGate` at
`internal/identity/app/command/flow_integration_test.go:405`.

---

## 5. Architecture tests

### The 1% cap is already exceeded, and nothing measures it

**No "1%" target, ratio, or cap is defined anywhere in the repo.** A grep of the arch
suite, `docs/`, and the Taskfile returns nothing. The cap is an external constraint with
no instrument behind it. Under every plausible reading it is exceeded:

| gate | excepted | denominator | rate |
|---|---|---|---|
| `AuditChainColumnsOnTenantTables` | 47 | 134 tables | **35.1%** |
| `ListHandlersBoundedByPaginationShape` | 19 | 60 list handlers | **31.7%** |
| `TenantEntitiesCarryTenantID` | 15 | 83 aggregates | **18.1%** |
| `CommonPackagesAreClassified` | 63 | 366 packages | **17.2%** |
| `RepoTenantScopedReadsUseTxScopeTenant` | 27 | 189 `_pg.go` | **14.3%** |
| `NoRawSQLInTests` | 176 | 1944 test files | **9.1%** |
| `AdaptersJoinParentUoW` | 11 | 189 `_pg.go` | 5.8% |
| `EveryAuthenticatedRouteHasMiddleware` | 15 | 347 routes | 4.3% |
| `RoutesPrefixedAPIV1` | 7 | 347 routes | 2.0% |

Aggregate readings: **466 entries** across **32 allowlists** in 18 files; **227 distinct
excepted files** of 3906 (5.8%); **28 of 338 in-package gates** carry an allowlist (8.3%).

### Three structural problems

1. **`TestArch_NoRawSQLInTests` is a known-findings ratchet.**
   `internal/architecture/test_parity_arch_test.go:342` holds a `map[string]int` of
   per-file exact literal counts — 176 entries, 38% of all exceptions, and precisely the
   artifact the documentation says does not exist.
2. **The doc's opening claim is false.** `internal/architecture/KNOWN_VIOLATIONS.md:6`
   states "no ratchet, no known-findings file, no ceiling and no skip path." The repo has
   a known-findings file (that one), a ratchet (above), and **5 `t.Skip` sites**, one of
   which permanently skips a "forward-compat gate" for `-trimpath`. The doc's "0 currently
   skipped" is wrong.
3. **Allowlist entries are never validated against the tree.** Two are already dead:
   `internal/common/email/gateway.go` (the package is now `email.go` + `pseudonym.go`)
   and `internal/platform/adapters/platform_lead_reader_pg.go` (now
   `lead_account_reader_pg.go`). Four more are abbreviated (`identity/…` for
   `internal/identity/…`), so they match by suffix. Only the raw-SQL gate validates its
   entries; the other 31 allowlists do not.

**Worth crediting:** every `AuditChainColumnsOnTenantTables` exception carries a specific
rationale and an ADR cite, and the reasons hold up (outbox sinks, event-fed projections
with no human author, append-only ledgers with differently-named actor columns). This is
deliberate, documented exception design. The issue is that a gate exempting 35% of its
population is no longer proving much.

---

## 6. graphify: over- and under-tested surfaces

The graph at `graphify-out/graph.json` (41,856 nodes) indexes production code only — it
excludes `*_test.go` — so it was used for the handler surface and greps for test files.

**Over-tested in E2E** (the same route re-proven as replay / refusal-scope /
impersonation / operator-scope variants): platform marketplace purchase+checkout (~36
funcs), identity login+credential routes (~40 across 6 files), identity impersonation
(~25), orders list grammar (~22 across 10 files), account recovery (24),
`mutation_dto_*` (11).

**Under-tested in unit** — production logic with no unit coverage:

**Corrected 2026-12-22 (Wave 1).** Two entries were wrong about the tree as it stood, and
two were real gaps that Wave 1 has since filled:

- `internal/common/pgconv/pgconv_test.go` holds **ten** tests and
  `internal/common/listquery` holds **26** across seven files — both counted as "zero test
  refs". The audit's grep matched call sites in test files, not the packages' own tests.
- `internal/common/commercepolicy/gstrate.go`'s validation is reached by
  `policy_test.go`'s `TestCheckGSTRate` and `TestValidate_RejectsDuplicateGSTRates`; the
  seeded label and the sort order were genuinely uncovered, and Wave 1 added the three
  tests that pin them.
- `internal/tasks/app/jobs/overdue_scan.go` had no test in the package when this audit was
  written. Wave 1 added `overdue_scan_test.go`: the injected clock and batch bound, one
  failing row not abandoning the batch, a list error surfacing as the job's error, and the
  constructor's four panics.
- `internal/common/homefacts/homefacts.go` is 308 lines of **types and two const blocks**
  with no functions at all, so there is nothing to unit-test and the "no test file" line
  should not be read as missing coverage.

- `internal/{orders,purchase,notifications,imports,dispatch,companysettings,tasks}/app`
  — 8 module facades with no test file. Low risk (thin wiring), but inconsistent: identity,
  platform, crm and inventory do test theirs.

---

## 7. CI/CD bottlenecks

No timing data exists in the repo, so everything here is read from the workflow and
Taskfile unless marked measured.

### Critical path

- Touching `cmd/**`, `migrations/**`, `go.mod` or `docker/**` → `changes → docker.build →
  docker.smoke`, two **serial** jobs, **~6–9 min**. `ci.yml:35` claims "CRITICAL PATH
  ~5–6 min (heaviest single job)", which misses that docker is two chained jobs.
- `internal/**` only (docker skipped) → an integration shard or `unit`, **~4–5 min**.

### Ranked bottlenecks

1. **CI never uses the shared Postgres that already exists.** ~34 container boots and
   ~61 full 320-migration applications, against **1** needed. This dwarfs everything
   else. The fix is a job-level `services:` Postgres with `LK_TEST_DATABASE_URL` set, or
   a prebaked template image.
2. **`cmd/api` is sharded by test count, not duration.** `scripts/testlist/testlist.go:72-89`
   deals sorted names round-robin. Measured slices are 69/69/69/68 — count-balanced, but
   a 2s test and a 30s saga weigh the same, and no timing feed exists to fix it properly.
3. **Every `cmd/api` shard compiles the test binary twice** — `go test -list` then
   `go test`. 12 shards × 2 = 24 compiles; the local `scripts/testslices` does the same.
4. **`docker.smoke` rebuilds with no layer cache** — the build job's GHA cache is not
   passed to smoke, so the api image is compiled twice per pipeline.
5. **`postgres:17-alpine` is pulled 28×**, once per runner, with no image cache.
6. ~~**`task ci:full` cannot pass.** `Taskfile.yml:168` runs the *unsharded* integration
   suite with `-race` and `-timeout=15m` over `./...` — including `cmd/api`, which is
   ~28 min *without* race.~~ **Corrected 2026-12-22 (Wave 1):** `ci:full` never ran that
   command. `ci:full` is three steps — `ci:race`, `test:int`, `ci:smoke` — and the
   `-race … ./...` line sat in `ci:test:int`, which no workflow and no `ci:full` step
   invokes. The finding was real about the *command* (it could not have passed: `-race`
   on a ~28-minute `cmd/api` binary against a 15-minute bound) and wrong about who calls
   it. Wave 1 repaired `ci:test:int` in place: it now runs the same package set and the
   same 15-minute bound as `test:int`, with `cmd/api` dealt across slices rather than run
   as one binary, and it carries the JUnit output it exists for. So the 55 test files that
   name it as their timeout bound stay true.

   The command's remaining home is `ci:test:int:shard`, which is what CI's matrix runs
   and where `-race` belongs.

### Not a bottleneck

The architecture suite measured **25.4s** for 348 funcs. `sourceTree` / `parseSource`
already memoise reads and parses. Leave it alone.

---

## 8. Documentation contradictions

The tree and its own documentation disagree in four places. Each is cheap to fix and
currently misleads the next reader.

| claim | reality |
|---|---|
| `faketest` adopted everywhere (`docs/plans/2026-12-21-e2e-reclassification.md`) | 1 importer; 164 `cmd/api` files hand-roll fixtures |
| every `*_e2e_test.go` holds a `TestE2E_` func | **18 files** violate it |
| "no ratchet, no known-findings file, no ceiling and no skip path" | all four exist (raw-SQL `map[string]int`, `KNOWN_VIOLATIONS.md`, 5 `t.Skip`) |
| "230 tests total. 0 currently skipped." | 348 funcs, 5 skip sites |

---

## 9. Highest-value next moves

Ordered by value per unit of risk.

1. **Set `LK_TEST_DATABASE_URL` in CI** — removes ~33 container boots and ~33 full
   migration replays. Largest single win; the mechanism already exists and is proven
   locally.
2. **Add a real harness guard** so `TruncateAll` / `GiveBack` fail fast when called from a
   `t.Parallel()` test. Today the rule is prose enforced by nothing.
3. **Define and wire the exception metric.** The <1% cap is currently unmeasurable.
   Cheapest honest definition: allowlisted entries ÷ units each gate examines, reported
   per gate and published by `scripts/archrelaxations` alongside the table it already
   generates.
4. **Validate allowlist entries against the tree** — 2 dead, 4 abbreviated. The raw-SQL
   gate already shows the pattern; extend it.
5. **Fix the two `money.go` overflows** and add the `gstrate` / `homefacts` / `pgconv` /
   `overdue_scan` unit tests. These are the only *correctness* items in this audit;
   everything else is structure.
6. **Reconcile the plan doc** with the four contradictions above.

---

## 10. Method and limits

Counts were measured directly from the working tree (file and func tallies, allowlist
extraction bounded to the generated region of `KNOWN_VIOLATIONS.md`, grep-based
references). The audit did not run the test suite: the ~28-minute `cmd/api` binary plus
Docker made a full green run impractical, so **no wall-time is measured** and all CI
durations are estimates. `leadkart-web` was out of scope. The E2E port/journey split of
the ~15 mixed files is judgment-based, ±a few funcs each. The two `money.go` overflow
paths were reasoned from source, not executed.

## 11. Execution plan

The findings above are being executed in three waves.

**Wave 1 — infrastructure and correctness (in progress)**

Status as of 2026-12-22, after the landing pass. Each line names the artifact that proves it,
so the next reader can check rather than trust.

1. **CI shared Postgres — landed.** `_go-test.yml` starts `docker/compose.testdb.yml` on the
   runner and sets `LK_TEST_DATABASE_URL` from it; the `integration` job passes
   `needs-postgres: true`. Each shard job runs one server and one migrated template.
2. **`cmd/api` double-compile — landed.** The listing carries the run's build-affecting
   flags: `scripts/testshard -flags="-race -cover"`, and `scripts/testslices` passes `-cover`
   for its own `-coverprofile`. Go keys its build cache on the flag set, and `-cover` and
   `-coverprofile=<path>` produce byte-identical test binaries (verified by comparing
   `go test -c` output), so the listing's compile is the run's compile. `ci:test:int` and
   `test:int:cmdapi` also stopped running `cmd/api` as one binary.
3. **Harness guard — landed.** `internal/common/pgtest/serial.go` adds `requireSerial`, which
   `TruncateAll` and `GiveBack` call. It probes the testing package's refusal rather than
   inspecting flags, and fails closed on an unrecognised panic. `serial_test.go` covers the
   accepted serial case, the refused parallel case against the real `*testing.T`, the
   fail-closed case, and the pass-through. Blast radius measured before landing: one function
   repo-wide combines a truncating test with `t.Parallel()`, and it is the parent, which the
   per-test latch does not touch.
4. **`money.go` — landed** (both overflow paths), with tests for `Format` at `math.MinInt64`
   and for `ParsePaise`'s overflow guard.
5. **Unit tests — landed for what was missing.** `gstrate_test.go` (label, sort order, slab
   copy) and `overdue_scan_test.go` (clock, batch bound, per-row failure, list error, ctor
   panics). `pgconv` and `listquery` already had tests; `homefacts.go` has no functions.
6. **`ci:test:int` — repaired in place** (see §7, item 6). It runs the `test:int` package set
   and bound with its JUnit output intact, so the test-file comments that cite it stay true.
7. **identity — comments only.** The three fixture files still run three TestMains; under one
   server they clone from one template, so the cost the audit counted (three containers) is
   gone without a source change. Their headers now say what actually happens.
8. **Documentation — this section is that work.** §2, §6 and §7 carry the corrections above.
9. **Concurrent-only plan-gate flakiness — landed.** `pgtest.resetSession` ends a
   transaction a released connection was left inside before it resets the session
   (`internal/common/pgtest/container.go`), and
   `TestPool_HandsAConnectionLeftInATransactionBackWithoutIt`
   (`internal/common/pgtest/pool_integration_test.go`) proves the hook returns the
   connection idle. The `TRUNCATE` start half in `GiveBack` that was written while
   diagnosing this is **not** in the tree: it empties a table a test has already seeded
   (`internal/crm/adapters/lead_owners_integration_test.go:27`). `dispatch`'s
   `seedRealisticNotes` (`internal/dispatch/adapters/home_facts_integration_test.go`) had
   its `GiveBack` below the 11,000-row insert, which priced the plan on the seed it
   could not see; the call now sits above the insert. Evidence and the measurement the
   fix is judged by are in §3.

Still open from the audit, in Wave 1's own scope: nothing measured. Wave 1's remaining risk is
the one this pass could not measure — CI wall time and the container/migration counts, which
only a runner can confirm.

**Wave 2 — deferred.** The ~310 E2E reclassifications (Section 4).

**Wave 3 — deferred.** `TestArch_` allowlist work, the exception metric, and allowlist
validation (Sections 5 and 9, items 3–4).

---

## 12. Raw SQL in tests, and what a plan gate actually certifies

This section records the 2026-12-23 pass over the `NoRawSQLInTests` corpus (176 allowlisted
files of 1,944 test files, 9.1%) and the finding it produced about the plan gates.

### The two failure shapes that matter

The gate itself only counts SQL literals. The audit asked the narrower question: **where does a
test hand-write a statement when a shipped sqlc query already covers the same fact?** Two shapes
fail the tests' own purpose.

1. **An assertion through raw SQL.** The test stops proving the shipped read. Expected and actual
   both come from hand-written SQL, so a change to the shipped query's columns, joins or filters
   passes unnoticed — the assertion is a mirror, not a check. It also duplicates the query, so the
   copy and the shipped statement drift apart on their own.
2. **A seed through raw SQL where a shipped write path exists.** The seed writes a state the
   application can never produce (`quantity_on_hand` set directly, skipping the movement journal;
   `own_brand` flipped behind the aggregate's own update path). The test then proves the read
   against an impossible database, and the writes deliberately not covered by a shipped path stay
   invisible.

Both are fixed in the same way: use the shipped read or the shipped write, and let the raw
statement go away. Where no shipped read exposes the fact — see the two exceptions below — the
literal stays and its `arch-test:raw-sql-reason` header says which fact has no shipped read.

### Sites fixed in this pass

| file | was | now |
|---|---|---|
| `internal/inventory/adapters/product_repository_explain_integration_test.go` | hand-written `EXPLAIN (FORMAT JSON, ANALYZE, BUFFERS)` of a SQL shape *copied* from `products.sql`, asserting "any Index Scan flavour" over a 200-row repository seed | `ShippedStatement("sql/products.sql", "ListProductsByTenantPage")` + `PlanBoth` (custom *and* generic, first page *and* mid-cursor), asserting the named index, no `Seq Scan`, and no `Sort`; seeded 6×200 beside a 200-company tail |
| `internal/inventory/adapters/stock_movement_repository_explain_integration_test.go` | same pattern | same, over `ListStockMovementsPage` |
| `internal/inventory/adapters/home_facts_integration_test.go` | `UPDATE inventory.batches SET quantity_on_hand = $2, quantity_quarantined = $3` as the owner | `BatchRepository.UpdateByID` + `Batch.ApplyMovement(MovementAdjustment / MovementQuarantine)` |
| `internal/inventory/adapters/product_list_filters_integration_test.go` | `UPDATE inventory.products SET own_brand = true`, `SET hsn_code = …` as the owner | `products.UpdateByID` + `product.Update{OwnBrand}` / `product.Correct{HSNCode}` |
| `internal/inventory/adapters/product_sorts_integration_test.go` | five `UPDATE inventory.products SET name = …` as the owner | `products.UpdateByID` + `product.Update{Name}` |
| `internal/orders/adapters/money_lock_integration_test.go` | two assertion `SELECT`s of the receivable projection's figures | `ReceivableStore.Get` (the invoice's row) and `.OpeningFigures` (the `(kind, document)` row) |
| `internal/purchase/adapters/credit_applications_integration_test.go` | `SELECT count(*) FROM purchase.supplier_payments WHERE …` | `PaymentReader.ListPage` (the shipped payments list read, freed of the cancelled filter) |
| `internal/dispatch/adapters/home_facts_integration_test.go` | `GiveBack` below an 11,000-row insert, so the compaction priced the plan on a table it could not see | `GiveBack` above the insert |

Those files drop their raw literals, so `rawSQLInTestsAllowList` entries and counts change with
them; `go run ./scripts/archrelaxations -w` re-syncs the table, and `TestArch_NoRawSQLInTests`
plus `TestArch_KnownViolationsMatchesTheCode` are the check.

### Sites inspected and deliberately left

- `internal/orders/adapters/money_lock_integration_test.go` reads
  `orders.receivables.invoice_number` for an **opening** row. No shipped read returns that key:
  `ReceivableStore.Get` is keyed by invoice, and `OpeningFigures` carries only outstanding and
  applied amounts. Asserting the aggregate's `Number()` through `GetByID` would not prove the
  number fill wrote onto the receivable, which is what the test is about. The literal stays.
- `internal/dispatch/adapters/home_facts_integration_test.go`'s `seedNote` writes
  `dispatch.consignment_notes` with a superset of the shipped `InsertConsignmentNote` columns
  (it also sets `dispatch_attempt_id`, `dispatch_requested_at/by`, `dispatch_failure_code`,
  `dispatch_failed_at`, which only the 25-parameter `UpdateConsignmentNoteState` names).
  Converting it would need the shipped INSERT plus a second shipped UPDATE and would still be raw
  SQL, and `pgtest.Statement` is a plan harness with no `Exec`. Not a defect.

### The plan gates were measuring a cost model production does not use

The largest finding of the pass, and it is not about SQL text at all.

`docker/compose.prod.yml` runs Postgres with `random_page_cost = 1.1` and
`effective_cache_size = 1GB`. `docker/compose.testdb.yml` set neither, so **every** plan gate —
plan *and* the `pg_stat_get_xact_tuples_returned` reads it measures with `ANALYZE` — was taken
under Postgres defaults (`random_page_cost = 4`, `effective_cache_size = 128MB`). The gates were
certifying a plan for a server that does not exist, in both directions: asserts could pass on a
test server whose planner would never choose the plan in production, and could fail on a seed the
production cost model plans correctly.

The fix is one place, at database level: `internal/common/pgtest/server.go` `Server.create`
issues `ALTER DATABASE <clone> SET random_page_cost = 1.1` and `SET effective_cache_size = '1GB'`
for every clone, from a documented `plannerCosts`. Database-level beats the alternatives:
a DSN `options=-c …` is wiped by `resetSession`'s `RESET ALL`, and a compose `-c` needs the test
server recreated.

What it flipped: the crm follow-up walk gate (`TestFollowUps_WalksReadTheirIndex`) had been
recorded as reading 210 rows for a 20-step budget; under one cost model it reads **20 for 20**
(and the lead-owner walk 51 for 51) and the whole `internal/crm/adapters` package is green. The
products keyset gate had been passing on a 200-row seed whose plan the planner is *right* to sort
— the reason that gate now seeds a realistic table and asserts two plan modes.

**The rule this leaves behind: a plan gate owns the storage statistics of the tables it prices a
plan on, not just their rows.** A seed of 200 rows in a package where another test has left 6,000
in the same table prices nothing.

### What the corrected cost model then flipped, and what the gates had wrong

Running every plan-gate package under the production costs surfaced two gates that had been
certifying an exact index set that was never a contract. Both are the same shape: a **semi-join
whose probe index is cheaper under `random_page_cost = 1.1`**, because a unique key that already
leads with the constants the predicate binds beats the broader index the gate had pinned.

| Gate | Had been asserting | The plan now, and why it is right |
|---|---|---|
| `TestQuotationSorts_ReadTheirIndex` `needs_approval` (orders) | the flag's semi-join probes `idx_orders_approval_requests_tenant_pending` | probes `uq_orders_approval_requests_pending_quotation` `(tenant_id, quotation_id) WHERE state = 'pending'` — the exact predicate, no sort key to carry |
| `TestBrowseStatements_*` (platform) | the purchases anti-join reads `idx_lp_lead` | reads `uq_lp_lead_tenant_live`, whose Index Cond carries both the correlated `lead_id` and the constant `tenant_id` |
| `TestBrowseStatements_SeekAtAMidListCursor` | the two `lead_purchases` reads take one named pair | either read (the policy's subquery, the anti-join) takes any of the three indexes |

The lesson is not "relax the gate". The lesson is that **which physical index serves one predicate
is a planner decision, and only the set of indexes a statement may reasonably read is a contract.**
`SortGateRow` grew an `AltIndexes map[string][]string` for exactly this: a want names the indexes
the plan may read in its place, a plan must read exactly one index of each want's group, and an
index outside the groups still fails the row — so the gate keeps the tightness that matters (no
Seq Scan, the sort policy, the keyset in the Index Cond, nothing unexpected read) without pinning
a cost decision. The mid-cursor gate had already carried the same idea in its own `wants [][]string`
form; it now enumerates the three indexes honestly instead of two pairs, one of which had named the
wrong read.

Two gates had also inherited a transcription error rather than a cost decision: the mid-cursor
gate's second alternative paired the anti-join's unique key with `idx_lp_lead`, an index the policy
read cannot use (its leading column is the very `lead_id` the policy does not bind). It passed only
because the first alternative happened to be the plan under the default costs.

### The one that was the seed, not the gate

`TestSagaStallPG_PlanReadsOnlyThePendingIndex` (dispatch) failed in a third shape: not one index
read in another's place, but **two read at once** — a `BitmapAnd` of `idx_cn_tenant_lead_waiting`
and `idx_cn_dispatching_requested` under a Bitmap Heap Scan. That is not an `AltIndexes` case and
must not become one: the plan the migration promises is an Index Only Scan of the pending index,
and what the planner weighed against it is a heap visit per pending row. Measured on the shipped
statement, as the platform, in the gate's own transaction:

| Seed | Plan under `random_page_cost = 1.1` | Cost |
|---|---|---|
| one note in 500 dispatching, **every open note dispatching** | `BitmapAnd(idx_cn_tenant_lead_waiting, idx_cn_dispatching_requested)` + Bitmap Heap Scan | 7.39 |
| one open note in 100, one dispatching in 500 (the ratio migration 20261214400004 documents) | `Index Only Scan idx_cn_dispatching_requested`, 0 heap fetches | 8.53 against 31.54 for the BitmapAnd |

The gate was right; the seed was the defect. With every open note also dispatching,
`idx_cn_tenant_lead_waiting` held *exactly* the pending set — the one case where reading it whole
beside the pending index prices as cheap as the index-only read — and the planner's `BitmapAnd`
estimate (the two selectivities treated as independent) collapsed the intersection to one row, so
the heap visit looked free. The seed now carries the mix a live book has, and a waiting note
carries no dispatch clock (never requested): a state the product writes. The measurement above is
the proof the gate stands on — the shape it pins is 3.7× cheaper than the shape it rejects.

**The rule this leaves behind: a plan gate owns the status mix of its seed, not just its row count
and statistics.** Two status distributions with identical cardinality and identical statistics
price two different plans; a fixture whose "open" set is the pending set tests a database no
production runs.

### Method and limits

The corpus was read through the gate's own allowlist and the files it names, not exhaustively:
`cmd/api`'s ~90 sites and the identity fixture files were swept for the two shapes and the ones
found were fixed per the table above. The plan-gate finding was found by reading
`docker/compose.prod.yml` against `docker/compose.testdb.yml` after a gate failed in a way its own
seed could not explain, and was confirmed by the harness change above with no in-test probe left
in the tree. Two auto-mode denials blocked the alternative mechanisms (writing the running test
server's cluster configuration, recreating the `lk-testdb` container), so the in-repo harness
change is the only mechanism in force — the already-running server keeps Postgres default costs
until it is replaced.
