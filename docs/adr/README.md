# Architecture Decision Records

One decision per file, Michael Nygard format (Context / Decision / Consequences / Alternatives Considered / Sources). Dated. Sealed once accepted — superseded by new ADRs, never edited in place.

## Index

| # | Title | Status |
|---|---|---|
| 0001 | Topology — Modular monolith | Accepted |
| 0002 | Architectural style — Hexagonal + DDD | Accepted |
| 0003 | Persistence default — State-based + outbox | Accepted |
| 0004 | DB layer — sqlc + pgx/v5 + squirrel + goose | Accepted |
| 0005 | Migrations — goose | Accepted |
| 0006 | Multi-tenancy — Postgres RLS + SET LOCAL | Accepted |
| 0007 | HTTP router — stdlib `net/http` ServeMux 1.22+ | Accepted |
| 0008 | Messaging — Watermill v1.5+ + watermill-sql outbox | Accepted |
| 0009 | Command dispatch — Application{Commands, Queries} facade | Accepted |
| 0010 | Background jobs — river | Accepted |
| 0027 | Audit log — outbox doubles as audit | Accepted |
| 0028 | SecurityStampCache + stale-write fence | Accepted |
| 0029 | Two-binary deploy: cmd/api + cmd/worker | Accepted |
| 0030 | Canonical public-API HTTP middleware chain | Accepted |
| 0031 | HTTP idempotency via `X-Command-Id` | Accepted |
| 0033 | Tenant context — `tenant.FromContext(ctx)` package func | Accepted |
| 0034 | Go version — 1.26.2 (post Phase 1 dep-bump) | Accepted |
| 0035 | Event sourcing scope — zero modules at v0.1 | Accepted |
| 0036 | Permission model — closed-set catalog + Role + per-Membership overlay | Accepted |
| 0037 | sqlc generated-code package layout — dedicated `db` subpackage | Accepted |
| 0038 | Pagination strategy — cursor (keyset) over offset | Accepted |
| 0039 | Per-request scope selection — JWT.is_platform + X-Tenant-Id header | Accepted |
| 0040 | Search strategy — `pg_trgm` now, Postgres FTS at Phase 4, defer dedicated infra | Accepted |
| 0041 | CQRS read models via outbox subscribers | Accepted |
| 0042 | Cache TTL strategy — per-use-case profiles with jitter | Accepted |
| 0043 | Frontend topology — SvelteKit BFF (adapter-node) + Go API | Accepted |
| 0044 | Enumeration safety — 404 on no-access for guessable identifiers | Accepted |
| 0045 | Scoped JWT impersonation — AWS STS AssumeRole + RFC 8693 `act` claim (design; impl in Wave 4) | Accepted |
| 0046 | OpenAPI spec-first contract + Scalar `/docs` | Accepted |
| 0047 | Layer-boundary discipline — `app/` cannot import DB driver / sqlc / concrete adapter | Accepted |
| 0048 | `internal/platform/` merged into `internal/common/` (TDL strict-canon alignment) | Accepted |
| 0049 | URL design rules + route-registration arch gate + integration-tag compile gate | Accepted |
| 0050 | OpenAPI as code-of-record + spec/code drift CI gates | Accepted |
| 0051 | Single-module types move out of `internal/common/` to `internal/identity/` | Accepted (amended 2026-12-12: the four closed `common` lists) |
| 0052 | Canonical slug lookup via `?slug=` query param | Accepted |
| 0053 | `MustChangePassword` flag + account lockout (NIST 800-63B §5.2.2) | Accepted |
| 0054 | Role hierarchy — organizational tree (NO permission inheritance) | Superseded by 0058 |
| 0055 | Permission-elevation approval workflow | Accepted |
| 0056 | Impersonation context propagation via outbox metadata | Accepted |
| 0057 | Email decoupling via subscribers (outbox-driven send) | Accepted (email flows superseded by 0078) |
| 0058 | Role hierarchy as join-table aggregate (supersedes 0054) | Accepted |
| 0059 | Platform module — aggregates + events | Accepted |
| 0060 | CRM module — aggregates + events | Accepted |
| 0061 | Inventory module — aggregates + events | Accepted |
| 0062 | TDL test pyramid + per-aggregate fakes canon | Accepted |
| 0063 | Orders module — state-based aggregates + saga | Accepted (§4 dispatch edge superseded by 0086) |
| 0064 | Outbox as pure relay + Watermill Forwarder + RLS-where-it-matters (supersedes 0027 in part) | Accepted |
| 0065 | Lead marketplace — multi-buyer + tiers + dynamic pricing (supersedes 0059 in part) | Accepted |
| 0066 | Go 1.24–1.26 canon sweep + shared pgconv + arch-gate upgrades (transitive guard, depguard, visibility) | Accepted |
| 0067 | Canonical Watermill cqrs messaging stack — EventBus/EventProcessor + wire-alias marshaler + resilience + durable DLQ (completes 0064; supersedes 0008/0009 in part) | Accepted (amended 2026-12-12: the transaction in context stays; `RequireTx` removed with ADR 0086) |
| 0068 | Authorization hardening — tenant.admin implication, X-Tenant-Id, must-change enforcement, refresh grace | Accepted (D12 amended 2026-12-12: LockoutPolicy) |
| 0069 | Rank hierarchy and grant authority — tiers, act-downward, grant ceiling, role edits act on holders, approver rule, owner invariants | Accepted |
| 0070 | Company commerce settings — one owner module, a versioned policy with full history, event-fed replicas in Orders and Inventory | Accepted |
| 0071 | Data is retained: people active or inactive, companies pending, active or suspended; privacy erasure deferred | Accepted |
| 0072 | Dispatch is one database transaction: stock, order and consignment note change together, or none of them change (amends 0063 §4 and 0071) | Superseded by 0086 (2026-12-13) |
| 0073 | Inactive, never deleted: products, roles and drug schedule classes are deactivated and reactivated, never deleted (extends 0071) | Accepted |
| 0074 | A successful write answers the resource exactly as the GET answers this caller (204 without the read gate or after a failed read), never an error after the commit | Accepted |
| 0075 | Which lead-linked records a caller sees: own, team or all, decided by permissions (orders, quotations; CRM through the same rule) | Accepted (amended by 0076) |
| 0076 | Organisation hierarchy, record visibility and the people lifecycle: the reporting tree decides team scope, a write follows the read, a leaver rewrites nothing, platform access is logged with a reason (amends 0069 D3 and D8, 0075) | Accepted (amended by 0077) |
| 0077 | A deactivation hands the leaver's work on: the plan rides the deactivation, requests are cancelled, reports re-parented, leads and tasks move from the outbox to the team lead, a named member or the lightest-loaded teammate (amends 0076 L2, L8) | Accepted |
| 0078 | Account recovery without email: an admin resets a forgotten password (a temporary password shown once), a sign-in email changes by an admin's edit or an approved request, LeadKart staff decide for owners and multi-company people (supersedes the email flows of 0057) | Accepted |
| 0080 | Bulk import: browser-driven chunks (approach B), credential-less imported people, `X-Command-Id` on the bulk routes, a per-company budget, and one event-fed import log (`imports` module, `GET /imports?kind=`) | Accepted (amended 2026-12-12: the kind list) |
| 0081 | Workbook importer: the workbook kinds land per row (created, incomplete, already there, to fix), one source-key ledger, the Import inbox for rows to fix, claimed and held in the kind's chunk transaction through a composition-root bridge; `users` keeps the strict contract | Accepted (superseded in part by 0084) |
| 0082 | Event schemas are pinned: every topic stays v1, a pre-launch baseline is recorded once (Task X6), then only an optional field may be added | Accepted |
| 0083 | One event per domain fact, and a `Registered` event on every creation path (`Registered` domain fact, topic names kept) | Accepted |
| 0084 | Imports: each module owns its source keys, the Import inbox is fed by events, a retry is the owning module's command (supersedes 0081 in part; amends 0080) | Accepted |
| 0085 | The composition root binds queries; no bridge runs a command (ADR 0086); the repository grammar and its named exceptions | Accepted |
| 0086 | Cross-module work is a saga: dispatch, goods receipt and the debit-note return are saved Pending, then confirmed or failed by events; no cross-module transaction (supersedes 0072; reverses D1) | Accepted |
| 0087 | Every write is audited at the edge: one row per mutating request (refusals and anonymous writes included), an operator's foreign-scope write is that one `platform.scope.write` row, post-response with an alerted failure counter; the Import inbox records its last editor (amends 0076 P4 and A1); amended 2026-12-20: listed read-only POSTs are not audited | Accepted |
| 0088 | Staff two-step sign-in: one TOTP factor per person (sealed, recovery codes as HMACs), asked after the password and before the company choice, enrolment forced for staff in `required`; step-up (5 min impersonation, 8 h every request into another company); wrong codes signed in are 403; support reset; no replay capture | Accepted |
| 0089 | List sort and filter: `sort=key:dir` from a closed per-list set, one statement and index per sort, nulls a cursor state, cursor v2, the shared `listquery` grammar and error codes, prefix search over stored keys, `Scope.Narrow`, `pgtest.SortGate`, one list-key registry (amends 0038, 0040) | Accepted |
| 0090 | The lead marketplace: purchase saga, lead account and allowance, `lead_sold_out` opacity exception, catalogue and tiers, checkout, distribution rules, allowance alerts (amends 0065) | Accepted |
| 0091 | The documents module: A4 renditions archived once, S3 storage with Object Lock, expiring share links, locked-down Gotenberg renderer | Accepted (rendering and storage superseded by 0097) |
| 0092 | Exports and reports are audited reads: a `/export` route is recorded as `api.export`, own company only, probe then stream; the report envelope v0; report and export permissions (amends 0087, 0051) | Accepted |
| 0093 | Sign-in captcha: ALTCHA proof of work, checked before any account lookup, single use, `off` until the web widget ships (amends 0068 D11) | Accepted |
| 0094 | Exports are built by a River job and announced by a notification: `POST …/export` answers 202, the file lives 24 h in its own unlocked bucket, download is requester-only and audited (amends 0092) | Accepted (storage place superseded by 0097) |
| 0095 | People (workdays, holidays, attendance) is its own module and schema | Accepted |
| 0096 | Rep activity is an insert-only fact table folded at read time | Accepted |
| 0097 | No PDF renderer and no object store: documents are HTML pages the browser prints; pages, uploads and export files live in Postgres (supersedes 0091 and 0094 in part) | Accepted |

Companion to 0068 and 0069 (not an ADR): [every API change the web BFF must handle](../BFF_API_CHANGES.md).

ADRs 0011–0026 + 0032 land as the relevant code lands per the master plan.
