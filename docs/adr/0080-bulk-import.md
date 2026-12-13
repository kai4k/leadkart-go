# ADR 0080 — Bulk import: browser-driven chunks, credential-less imported people, and one import log

**Status:** Accepted (owner, 2026-12-07)
**Date:** 2026-12-07

Builds on ADR 0079 (imported members are created Inactive and activated later), ADR 0031 (`X-Command-Id`), ADR 0006 (row-level security), ADR 0067 (outbox events, at-least-once delivery, idempotent handlers) and ADR 0076 (platform staff are never named to a company). Design: `2026-12-07-bulk-import-design.md`; plans `2026-12-07-import-1-account-states.md` and `2026-12-07-import-2-wizard-and-team.md`.

## Context

A company moving to LeadKart arrives with its team, suppliers, products, leads and customer accounts in spreadsheets (often a MARG export), up to about 10,000 rows a file. Typing them in is not an option. Users are the first kind built; suppliers, products, leads and customer accounts follow on the same contract.

## Decision

**The contract (one per kind, `internal/common/bulkimport`).** A kind's bulk route takes one chunk: `{dry_run, import_id, file_name, last_chunk, rows}`, 1 to 500 rows, body under 1 MiB. A dry run validates every row and writes nothing; a commit is one transaction, all or nothing per chunk, and answers per-row results (`200`) or the per-row errors with nothing written (`422 import_chunk_refused`). The closed list of kinds is `suppliers, products, users, leads, customer_accounts`. Each module that owns a kind emits two chunk events from the chunk's transaction (outbox): one for a committed chunk, one for a refused chunk, both carrying `bulkimport.ChunkFacts` (import, chunk, kind, file name, actor, counts, `last_chunk`, time).

**Approach B: the browser drives.** The browser reads the file, maps columns, shows the preview and sends chunks; Go validates (dry run) and creates (commit). Go keeps no draft and no staging table: the draft lives in the tab, and leaving mid-import asks for confirmation. The alternative (upload the file, stage it server-side, approve there) needs a staging store, a file parser per format on the server and a clean-up job, for no gain the owner wanted.

**`last_chunk` and `file_name` (this plan's additions, pre-flight F8).** The first contract had no way to tell a finished import from one abandoned between chunks, and no human name for it. A chunk now says whether it is the file's last one and the file's name (1 to 255 characters, the import log's bound, pinned by a test). Both ride the chunk events to the log.

**Imported people have no credential.** An imported member is created Inactive (ADR 0079) and their new person has no password at all until `POST /users/activations` issues a temporary one (shown once, changed at first sign-in). A person Active in another company joins with the login they have (`person_existed`, a commit-only warning). *Superseded by the ADR 0079 amendment (2026-12-09, per-company login): every membership has its own login, an imported member has none until activation, and `person_existed` is gone from every answer and from the import's warnings.*

**The dry run hides `person_existed`** *(superseded with the warning itself by the ADR 0079 amendment, 2026-12-09; the reason, that a dry run must not answer whether an address holds an account elsewhere, still holds for every dry-run verdict)*. A dry run is a cheap, repeatable read: answering "this email is a LeadKart user elsewhere" from it would let any importer probe which addresses hold accounts in other companies. Only a commit, which creates the member and is audited, says so.

**`X-Command-Id` through the BFF on the bulk routes only.** A chunk retried after a lost answer must not create twice; the existing idempotency middleware replays a stored `2xx`. The BFF forwards the header on the bulk routes only (Plan 2 Task 7), not on every route, so no other route's behaviour changes. Only `2xx` answers are replayed, so a refused chunk retried under the same command id runs again and is refused again; its chunk id is therefore derived, not random: `bulkimport.RefusalChunkID(tenant, import, command)` is a UUIDv5 (fixed namespace) of the three, so the retry carries the same chunk id and the log counts it once. A committed chunk keeps a random chunk id (its retry is replayed and emits nothing). Go therefore requires the header on every commit (`dry_run: false`): one without it is `400 import_command_id_required` (`errors: {"X-Command-Id": ["required"]}`), refused before the budget or anything else is touched, so neither guarantee rests on the BFF alone. A dry run needs none. A body over the 1 MiB limit is `413 import_chunk_too_large` with or without the header: without it `bulkimport.Decode` answers; with it the idempotency middleware refuses the body as for every route (never run, never stored, ADR 0031) and `bulkimport.AnswerOversized`, wired from cmd/api for the paths `bulkimport.Paths` lists, names the code. A new kind's route joins that list.

**The per-company budget.** Every bulk route of a company shares one budget, `rate_limit.bulk_import`: 30 a minute, burst 60, keyed by the company (`429 import_rate_limited` + `Retry-After`). A 10,000-row file is 20 dry-run and 20 commit chunks of 500, so the burst covers one whole file with re-checks, and the steady rate stops one company from monopolising the database. Each chunk answers inside the BFF's 10 s upstream timeout (500 rows: 0.45 s committed, 0.1 s dry run, on a development database).

**No `COPY` under row-level security.** `COPY FROM` is refused on a table with row-level security policies for a role that is not the owner. Bulk writes are one multi-row `INSERT ... SELECT FROM unnest(...)` per table, one statement per table per chunk, under the same tenant transaction and policies as every other write.

**The import log: one module, one read model.** A new bounded context `imports` (schema `imports`) keeps one line per import of a company: kind, file name, who, started, last updated, records created, rows failed, status. It is fed only by each kind's chunk events and read by `GET /imports?kind=` and `GET /imports/{importId}`.

- *Not Platform:* Platform is LeadKart's own operations (companies, staff); an import is a company's own record, under the company's row-level security.
- *Not per module:* five kinds in five modules would mean five tables, five subscribers' worth of rules and five "Past imports" endpoints with the same shape. One module subscribes to every kind's two events and answers one read model filtered by `kind`; a new kind adds its event pair and a line in the kind-to-permission map, nothing else.
- *Gate:* a kind is readable by whoever may import it (`users`: `identity.users.import`, with the platform equivalents under an operator scope). A kind not built yet is `400 import_kind_unavailable`; another company's import, or one of a kind the caller may not import, is `404`.

**Each chunk counts once.** Events arrive at least once. The log keeps a natural-key ledger, `imports.import_chunks` (primary key `chunk_id`, `INSERT ... ON CONFLICT DO NOTHING`; its foreign key names the line by `(tenant_id, import_id)`); a chunk already in the ledger is a no-op, and the ledger row and the line's update are one tenant transaction, so a failure leaves neither. A redelivered event and a retried refusal (same derived chunk id) therefore record nothing more.

**The line is the company's.** The import id is minted by the client, so the line's primary key is `(tenant_id, id)`: another company sending an id a company already used (a client bug, an operator's draft carried across a scope switch) gets a line of its own and never touches, or is refused by, the first company's. Chunk ids stay a global key: a committed chunk's is server-minted and random, a refused chunk's is derived from the tenant.

**Status, for chunks out of order.** Counts always add. The status follows the newest chunk only (by the chunk's time): a refused chunk stops the import, a committed chunk runs it (again, after a refusal), a committed `last_chunk` finishes it. An older chunk arriving late adds its counts and leaves the status and `updated_at` alone; `started_at` is the earliest chunk seen. A `running` import no chunk reached for 30 minutes reads `stopped` (computed at read time, nothing rewritten).

**Who, under ADR 0076.** The line stores the acting membership, or for LeadKart staff the operator's person id. The company reads `by_support: true` and no actor for a staff import; `operator_person_id` is answered to platform operators only.

**Never deleted.** The application role holds no `DELETE` on either table and no `UPDATE` on the ledger (grants migration, pinned by the privileges test).

**Audit chain.** Both tables are on the audit-chain allowlist of `TestArch_DBSchema_AuditChain`: the log is an event-fed read model whose writes are the audited chunk events of the owning module (the line names its actor), and the ledger is a system-written dedup table with no human author.

## Fitness function

`TestArch_SubscribersAreIdempotent` and `TestArch_HandlerNamesConstDefined` hold the log's two subscribers to a declared idempotency strategy (the natural-key chunk ledger) and named handlers; `TestArch_EveryTenantTableHasRLSAndForce` and `TestArch_EveryTenantTableHasRLSPolicies` hold both `imports` tables to forced row-level security; `TestArch_AuditChainColumnsOnTenantTables` holds the audit-chain exemption to its two named, justified entries; `TestArch_RouteHasSpecOperation` and `TestArch_BFFRouteGateTable` hold the two routes in the spec and the gate table. `TestAppRoleHasPrivilegesOnEveryApplicationTable` pins the never-deleted grants. The behaviour is held by the `importlog` domain tests (`TestEntry_*`), `TestRecordChunk_*` (`ARetriedRefusalCountsOnce`: two identical refusal events count once), `TestRefusalChunkID_OnePerCommand`, `TestImportMembers_ARetriedRefusalNamesTheSameChunk`, `TestImportsHTTP_*`, and the integration tests `TestImportLogRepository_*`, `TestRecordChunk_TheLedgerRowAndTheLineCommitTogether`, `TestRecordChunk_AnotherCompanysImportIDOpensItsOwnLine` and `TestImportLogSubscriber_FromIdentityEvents` (redelivery and a retried refusal through the real subscriber, command and repository). The command-id rule is held by `TestImportMembers_ACommitWithoutACommandIDIsRefused` and `TestE2E_UsersBulk_CommitWithoutCommandIDIsRefused`; the whole path (command, outbox, forwarder, subscriber, log) by `TestE2E_UsersBulk_ARetriedChunkCountsOnceInTheLog`.

## Consequences

- One "Past imports" view per app, one endpoint, one table; a new kind costs its event pair and one map entry.
- A chunk's records and its log entry are eventually consistent (outbox delay); the wizard shows the chunk's own answer, the log is for later.
- The ledger's foreign key to the line is deferred to commit, so the ledger row can be written before the line exists in the same transaction.

## Alternatives considered

- **Server-side staging (approach A).** Rejected above.
- **A log table per module.** Rejected above.
- **Dedup on the outbox message id.** A retried refusal is a new message; only a chunk identity derived from the command dedupes it.
- **`COPY` with `SECURITY DEFINER` functions.** Bypasses row-level security, which every tenant table relies on.

## Sources

- `docs/BFF_API_CHANGES.md` sections 5m, 5n and 5o.
- `internal/common/bulkimport`, `internal/identity/app/command/import_members.go`, `internal/imports`.

## Amendment 2026-12-12: the kind list (ADR 0084)

The per-row kinds are now `suppliers`, `products`, `batches`, `customers`, `customer_accounts`, `opening_receivables` and `opening_payables`; `users` keeps the strict contract. `opening_bills` is replaced by `opening_receivables` (Orders) and `opening_payables` (Purchase), and `customers` (CRM, permission `crm.customers.import`) is new; `leads` is removed from the list (it was never available). Each kind's module owns its keys and its chunk event, and the import log is fed by those events as before, now also the inbox's feed (ADR 0084). The log's "one module, one read model" decision stands. Gates: `TestArch_SpecImportKindListsAreComponents`, `TestArch_SpecImportKindsAreBulkimportKinds`, `TestArch_SpecImportRowKindsAreThePerRowKinds`.
