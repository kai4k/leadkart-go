# ADR 0062 — TDL Test Pyramid + Per-Aggregate FakeRepository Canon

- **Status:** Accepted (rewritten 2026-12-25)
- **Date:** 2026-05-25

## Fitness function

In `internal/architecture/`:

- `TestArch_EveryRepositoryHasFake`, `TestArch_FakeRepositoryHasCompileGate`,
  `TestArch_FakeRepositoryHasNoSync` — the fakes stay faithful and present.
- `TestArch_EveryDomainPackageHasTests` — rules have a home.
- `TestArch_EveryModuleHasFourLayers` — allows `service/` beside the four layers.
- `TestArch_DatabaseTestsLiveInAdaptersOrService` — inside a business module,
  an `integration`-tagged test sits only in `adapters/` or `service/`.

## Context

The first version of this ADR set the pyramid but the code did not follow it.
By December 2026 handlers were tested one by one over HTTP against a real
database, business corner cases were checked through SQL, no module had a
component test, and CI ran past its limit. A gate that required a test file per
handler pushed in that direction.

Source for the approach: Three Dots Labs, "Microservices test architecture" and
"4 practical principles of high-quality database integration tests", and the
`wild-workouts-go-ddd-example` repository. Their "service" is our module.

## Decision

Each level answers one question. A check is written once, at the lowest level
that can answer it.

| Level | Where | Question it answers | Database | Other modules |
|---|---|---|---|---|
| Domain unit | `domain/<aggregate>/` | Is the rule right, in every corner case? | no | none |
| App unit | `app/command/` | Does this command tell the right things to the right collaborators? | no | fakes |
| Adapter | `adapters/` | Does our SQL do what the method says? | yes | none |
| Component | `service/` | Is the module wired together? | yes | fakes |
| End to end | `leadkart-web` (Playwright) | Do the running parts connect? | yes | real |

### Domain unit

All business rules and all their corner cases, table-driven, no mocks. This
includes who may do what: the permission or ownership rule lives in the domain
and is table-tested there.

### App unit

Only where a handler orchestrates: it calls a neighbour, chooses between paths,
or has to handle a neighbour's failure. The test asserts what was sent and what
was saved. A handler that only loads, calls one domain method and saves has no
test of its own, and neither does a query that forwards to a read model. Such a
test proves nothing the domain and adapter tests do not.

### Adapter

The repository or read model against real PostgreSQL: save and read back, a
missing row, each update path, tenant isolation and row visibility, rollback,
constraints and triggers, and races (many goroutines, one wins). A rule that
exists only in SQL is tested here with its cases. Break the code once and see
the test fail. Thin wrappers around a third-party client have no test.

### Component

`internal/<module>/service/` builds the module's application from its
dependencies, taking every other module behind an interface the module owns.
`internal/host` passes the real bridges; component tests pass fakes. A component
test drives the module through its real HTTP routes or subscribers and checks
one happy path per main journey. A module has a handful of these, not one per
handler. No corner cases, no business logic in `service/`.

### Ports

`ports/` has unit tests only for logic of its own, such as error-to-problem
mapping or request parsing. It has no database tests. That every route is gated
is checked statically by the route arch tests.

### Removing a test

A test is deleted when what it checks is proven at its level, is glue, or is the
framework's behaviour. If it is the only proof of a rule, a tenant boundary, a
permission or a race, that proof is written at its level first.

### Per-aggregate fakes

`internal/<module>/domain/<aggregate>/<aggregate>test/fake_repository.go`:
exported, no `sync`, behaves like the real repository, carries a
`var _ Repository = (*FakeRepository)(nil)` gate, imports no adapter. App tests
use these; they do not declare their own.

### Where we differ from the source

- Each database test gets its own cloned database instead of sharing one.
- Database tests carry the `integration` build tag, and the CI database job runs
  only the folders that hold them, so unit tests run once.
- A fake per aggregate is mandatory; the source writes small mocks per test.

## Consequences

- Handler-level HTTP tests against the database go away. Their rules move down,
  and a few become component tests.
- A new handler needs a test when it holds logic, which review has to judge; no
  gate counts test files.
- A wiring mistake in a route outside the chosen journeys is caught by end-to-end
  tests or not at all.

## Amendment 1 — 2026-05-29: Outbox tests are subscriber-based, not state-based

### Why

The original §3 listed "outbox-row writes" as a SQL-contract concern
verified by integration tests reading the outbox table directly. In
practice this drove a `common/messaging/messagingtest/outboxtest.go`
helper that used `fmt.Sprintf` to inject schema names into raw SQL —
violating both the sqlc canon (ADR 0004) and the `internal/common/`
scope (TDL puts adapters in their owning module, not in a generic
shared package). The flake of
`TestTenantRepository_UpdateByID_PersistsActivatedOutboxEventInSameTx`
on PR #47 surfaced this — the helper's missing `id` tiebreaker
masked a production-readable consumer-side ordering bug.

The strict TDL canon (ThreeDotsLabs Wild Workouts, "Repository
pattern in Go" + "Database integration testing in Go") prescribes
testing event-emission behavior through the SUBSCRIBER side: real
forwarder, real Watermill pubsub, real subscriber records what
arrives. State-based reads of the outbox table are a leaky abstraction
that ties tests to internal table shape.

### What

For every aggregate that emits integration events via outbox:

1. The integration test wires a Watermill GoChannel +
   `adapters.NewOutboxForwarder` + a recording subscriber on the
   module's events topic.
2. The test runs the production code (`repo.Add` / `repo.UpdateByID`).
3. The test calls `forwarder.ForwardOnce(ctx)` to drain pending
   outbox rows.
4. The test asserts on what the subscriber recorded — events
   present, ordered, with the expected tenant_id metadata.

Tests MUST NOT directly query `<schema>.outbox` to assert event
emission. The forwarder + Watermill envelope are the canonical
observation surface — same shape production consumers see.

### Removed

- `internal/common/messaging/messagingtest/outboxtest.go` deleted.
- The arch-test allowlist for `messagingtest` raw SQL removed.
- New arch test `TestArch_NoDirectOutboxStateAssertions` forbids any
  `*_test.go` from selecting from `*.outbox` (heuristic: SQL
  containing both `FROM` + `outbox` outside `adapters/sql/` +
  `outbox_forwarder_test.go` — the forwarder itself legitimately
  inspects rows it's about to publish).

### Migration shape (per-module fixture)

Each module's `adapters/` test directory owns a small `outboxSubscriberFixture`
that combines GoChannel + drainSubscriber + OutboxForwarder.
References:
- `internal/identity/adapters/outbox_forwarder_test.go` —
  pre-existing `drainSubscriber` + `waitForCount` pattern that this
  amendment generalizes per-module.

### Scope of this override

This amendment supersedes §3's "outbox-row writes" bullet ONLY. The
other SQL-contract concerns (SQLSTATE translation, RLS enforcement,
partial-unique indexes, JSONB round-trips, EXPLAIN-under-RLS,
DB-trigger behavior) remain in the integration-test layer
unchanged — they're genuinely SQL-specific properties that no
subscriber-based test can verify.
