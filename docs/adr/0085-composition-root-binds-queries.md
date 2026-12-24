# ADR 0085 — The composition root binds queries; no bridge runs a command (ADR 0086); the repository grammar and its named exceptions

**Status:** Accepted (owner, 2026-12-12)
**Date:** 2026-12-12

Builds on ADR 0051 (the `common/` kernel), ADR 0072 (superseded by ADR 0086: dispatch and goods receipt were once the two cross-module transactions), ADR 0062 (TDL fakes) and ADR 0084. Design: `2026-12-12-go-conformance-design.md` §4.1 (C1), §4.5 (I4) and §4.10 (I7).

## Context

`internal/host/bridges` was meant to be type-converting glue. It had become a second application layer: raw SQL against other modules' schemas, a copied rank rule, repositories and `app/permissions` imported from other modules, and the importer's ledger and landers writing across modules in one transaction. No gate saw `cmd/` or `common/`, and the repository gate looked only at files named `repository.go`.

## Decision

**Reads.** A module reads another only through the owner's query handlers. The owner serves each read from its own adapters; the consumer declares the port it needs (`app/command` or `app/query`); a bridge binds the two by converting types and does nothing else. Event-carried replicas stay where they exist (the companysettings policy replicas, ADR 0070); they are not the general rule, because the callers here need the read now (the quote's GST state, a dispatch gate, the approver queue).

**Bridges** live only in `internal/host/bridges` (one package, one gate), in files not named `*_wiring.go`. A bridge may import another module's `app/query`, the consumer's `app/command` or `app/query` (the port it satisfies), other modules' `integrationevents`, the Identity shared kernel (`identity/domain/{tenant,membership,permission}`, `identity/ports/authn`) and packages on the closed `common` list (ADR 0051). A `domain` package may be named only for types and `Err*` sentinels used in error translation; a bridge never calls a domain function, never imports `adapters`, `ports` (except `authn`), an `app` root, `app/permissions`, pgx or `database/sql`, and holds no SQL literal.

**Wiring** (`internal/host/*.go`, `cmd/worker/*.go`, `bridges/*_wiring.go`) constructs adapters and handlers and passes them in. It holds no SQL, declares no type that satisfies another module's port, and has no methods beyond builders.

**`cmd/` holds no SQL.** No production file under `cmd/` holds a SQL literal, and none imports `jackc/pgx` or `database/sql`, except `cmd/bootstrap` (the seed is the database's own tool; exempt wholesale), `cmd/migrate` (the migration runner names the driver; its SQL lives in the migrations) and the listed pool-construction files, for `pgxpool` only (`cmd/api/wire_host.go`, `cmd/worker/main.go`, `cmd/worker/wire_host.go`).

**There are no write seams: a bridge binds queries only (ADR 0086).** No bridge names another module's `app/command` handler, none imports `internal/common/pg`, and wiring runs no command (it only constructs handlers). Another module's work is asked for by an integration event and answered by one: dispatch, goods receipt and the debit-note return are sagas (ADR 0086). This replaces the first form of this decision, a closed list of two write seams (`dispatch_shipment.go` and `purchase_stock.go`, each method starting with `pg.RequireTx`; ADR 0072), which the owner reversed on 2026-12-13. `pg.Savepointer` and `WithinSavepoint`, which only the importer's cascade used, are removed with the importer's bridge (ADR 0084).

**Rules live in the domain of the module that owns them.** App packages that held domain rules are replaced by domain services: `orders/app/decide` becomes `orders/domain/approval/decide.go` (`Limit`, `Covers`, `NearestApprover`, `DecideBox`, `NewDecisionFacts`); `identity/app/signin` becomes `identity/domain/signin`; `inventory/app/sellability` becomes `inventory/domain/batch/sale_window.go` (`SaleWindow`, `SaleWindowFrom(policy, now)`); the manufacture-date and maker-link judgements and the opening-stock rules become `receiving.Receive` and `batch.ImportSpec`. Create, update and import call the same function, in a `Strict` or `Lenient` mode: create and update pass `Strict`, only import passes `Lenient` (the catalogue rule `product.ResolveCatalogue`, `receiving.Receive`, `customeraccount.ParseTermsDays` and `supplier.GSTINClashes` are each called from both paths). `login.go` is split so no file of `identity/app/command/login*.go` passes 400 lines.

**The repository grammar is closed and checked in every domain file.** Every `type Repository interface` and every interface named `*Repository`, `*Ledger` or `*Store` under `internal/*/domain/` has only methods matching `^(Add|AddMany)$`, `^(Get|List|Count|Exists)[A-Z]\w*$` or `^Update(Open)?By(ID|IDs|Keys|Period)$`; a name containing `Or`, `Save`, `Upsert` or `Refresh` is refused. The allowlist is closed and each entry names its reason and its canon:
- **`login.Repository`: `UpdateByIDsOnFailedLogins`, `UpdateByIDOnSuccessfulLogin`, `UpdateByIDOnAcceptedElsewhere` and `AddLockEvents`** (ADR 0068 D12, amended below). One atomic statement is the rule that keeps the failed-login counter honest under concurrency (a read-modify-write would let parallel failures under-count). The statements take `login.LockoutPolicy{MaxFailures, Window, LockFor}`, a value object the domain builds; the SQL takes no knobs of its own (M1).
- **`impersonation.Store.Remove`.** An impersonation session is a time-boxed grant, not a business record: ending one must revoke it at once rather than at its TTL (ADR 0045; RFC 7009, token revocation). The never-delete rule (ADR 0071, ADR 0073) covers business records, and the audit trail keeps the session's history. The same reading is why it is not a deletion of a business record.
- **`notification.Repository.UpdateAllUnreadForRecipient`.** "Read all" is one set-based statement, `WHERE state = 'unread'`, which is exactly `MarkRead`'s rule; loading every unread notification to flip it adds a round trip per row and no invariant, and `UpdateByID` would discard `MarkedReadEvent` for no reason (EF Core `ExecuteUpdate` canon: a set-based write may bypass the aggregate when no rule needs it).

Nothing else is allowed. Fixes in the same sweep: `targetplan.UpdateMonth` is `UpdateByPeriod(ctx, tenantID, period, members, fn)`, a batch `UpdateFn` over one period's plans in one lock order (M7: documented here, so a reader does not take it for a loop of single updates); `customeraccount.Get` is `GetByID`; `AddOrRefreshTwins` of the inbox is `ListOpenTwins`, `UpdateByIDs` and `AddMany` in the projection's transaction (ADR 0084); `depositslip` and `bankaccount` move to `repository.go`.

**Small hygiene gates that ride with it (M2, M3, M4, M6).** Ports take `now func() time.Time` and never default it from the wall clock; a query handler depends on a `…ReadModel` interface declared in its `app/query` package, never on a `domain` repository; a handler's success path logs nothing at Info (extended to `ports/subscribers`); every domain package has a test and every `app/query` handler has a test file.

**What is built, and what is still to do (state of `conf/main` at this ADR).** The gates (below) are live and, since Task X5, strict: every finding fails, and the ratchet that held the violations predating them (`internal/architecture/testdata/ratchet/`, per-module lines that only shrank) is gone with its reader. Task X finished the bridges of the table in the design (§4.1). Lane X4E (X4E-1 to X4E-7) replaced the write seams with sagas, so no bridge runs a command and the `d1ClosedSeams` list is gone. No ratchet line outlived the plan.

## Fitness function

`TestArch_BridgesImportOnlyQueriesAndPorts` (the import rules of bridge files), `TestArch_CmdHoldsNoSQL` (no SQL or driver in `cmd/` outside the exemptions above), `TestArch_BridgesLiveInOnePackage` (no `var _ other.Iface = …` assertion and no type satisfying another module's port in `cmd/api` or `cmd/worker`), `TestArch_BridgesCallNoCommand` (strict: no bridge names a command handler or imports `internal/common/pg`, wiring runs no command), `TestArch_NoCrossModuleImports` (it scans `internal/common` too, ADR 0051), `TestArch_TDL_RepositoryGrammar` (the grammar and its allowlist), `TestArch_QueryHandlersReadThroughReadModels`, `TestArch_NoTimeNowInPorts`, `TestArch_NoNilNowDefault`, `TestArch_NoInfoLogOnHandlerSuccessPath`, `TestArch_EveryDomainPackageHasTests` and `TestArch_AppFilesUnder400Lines`. The allowlists the gates carry are recorded in `internal/architecture/KNOWN_VIOLATIONS.md`, generated from the code (`TestArch_KnownViolationsMatchesTheCode`).

## Fitness tests since removed

`TestArch_CrossModuleWriteSeamsAreClosed` and `TestArch_D1ClosedSeamsAreLive` were removed with ADR 0086; `TestArch_BridgesCallNoCommand` replaced them. The per-handler test-file gate was removed with ADR 0062's rewrite; `TestArch_DatabaseTestsLiveInAdaptersOrService` replaced it.

## Consequences

- A change to how Identity ranks a member is made once, in Identity, and every module that needs the answer asks its query handler.
- A bridge that grows logic fails a gate instead of a review.
- The repository gate's allowlist is the whole list of aggregates that mutate outside `Add*`, `Get*`, `List*`, `Count*`, `Exists*` and `Update…By…`; each has a canon cite above.
