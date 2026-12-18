# ADR 0089 — List sort and filter (ADR 0038 phase 2)

**Status:** Accepted (owner, 2026-12-17)
**Date:** 2026-12-17

**Amends** [ADR 0038](0038-pagination-strategy.md) (its "`?sort=` is a Phase 2+ ask" non-goal ships here) and [ADR 0040](0040-search-strategy-pg-trgm-now-fts-later.md) (new list searches are prefix ranges over stored `COLLATE "C"` keys). Builds on ADR 0004 amendment 1 (sqlc is the single data access), ADR 0006 (row-level security), ADR 0051 (the classified kernel) and ADR 0075 / 0076 (lead scope, the reporting tree). The number is assigned when the branch merges (monotonic on `main`, never reserved); so is every migration version of the lists slice.

## Context

Every Go list today pages forward on one fixed order baked into its statement (ADR 0038): newest first, or a due date. The lists wave (W3) gives the people who use LeadKart every day the sorts and filters a register needs: leads by last contact or next follow-up, orders by amount, stock by expiry, money lists by outstanding, multi-value status filters, date and amount ranges, owner and team filters and phone search. Done per list, that is some forty hand-rolled parsers, cursor shapes and error vocabularies, and the web would have to learn each one.

Two constraints shape the answer:

- **sqlc is the single data access** (ADR 0004 amendment 1). A dynamic `ORDER BY`, or a `CASE` choosing the order inside one statement, cannot be generated, gives the planner no index order, and turns every page into a sort of the whole company.
- **Row-level security** (ADR 0006). Measured in `crm/adapters/lead_directory_integration_test.go`: a trigram or `ILIKE` search behind the RLS predicate falls back to a bitmap scan of the whole company; only a range over a stored key is served by an index.

## Decision

### 1. Sort on the wire

- `sort=<key>:<dir>` (`dir` is `asc` or `desc`); `sort=<key>` alone means the key's first offered direction. One sort per request (a repeated `sort` is `invalid_sort`: a handler reads it with `ParseSortQuery` / `ParseSortQueryFor`, never `q.Get`); the tiebreak is always `id` in the sort's direction.
- Each list declares a **closed set of offered sorts** (key and direction) and a default, the first. Anything else is `400 invalid_sort`, whose `detail` lists the offered values comma-separated in the spec's order. A view or filter served by a dedicated statement offers only that statement's sorts (`ListSpec.ViewSorts`); another offered sort there is `400 sort_not_offered`, naming the view that excludes it, and a key alone there is the view's own direction of that key. An unknown value is always `invalid_sort` (one code).
- The OpenAPI document carries each list's contract in fixed places. On the list operation's `sort` query parameter: the offered values as the `enum` of its schema (an `allOf` with the shared `ListSort` schema), the default as its schema's `default` (the first value), and the per-view sets as the parameter's own `x-view-sorts` extension (a map of view to its offered values, the first its default; absent when no view narrows). On the operation itself: `x-list-key`, the list's registry key. At the document's top level: `x-web-only-lists`, the web-only keys. An operation with a `sort` parameter always carries `x-list-key`. A list operation answers `400` with the shared `ListQueryRefused` response. A test checks that the specs and the document agree.
- Every list answers `sort` (the applied value) at the top level beside `items`, `has_more` and `next_cursor`, so the web shows the sort the server used. The page shape is otherwise unchanged.

**The OpenAPI shape, exact.** Every list operation takes this one shape (the values below are an example), and `TestListSpecs_ListOperationsUseTheSharedComponents` refuses any other: the `sort` schema is an `allOf` of the `ListSort` reference and the list's own `enum` (the offered values in the spec's order), its `default` beside the `allOf`; the `400` is the `ListQueryRefused` reference. The two components exist exactly when an operation carries `x-list-key`: none does when the framework lands, so the first adopter (W3-3, CRM) adds both, verbatim from here, with its first list, and the test refuses either while no list uses it.

```yaml
paths:
  /api/v1/crm/leads:
    get:
      x-list-key: crm.leads
      parameters:
        - name: sort
          in: query
          schema:
            allOf:
              - $ref: '#/components/schemas/ListSort'
              - enum: ['last_contacted:desc', 'last_contacted:asc', 'name:asc']
            default: 'last_contacted:desc'
          x-view-sorts:          # only when a view narrows: view to its offered values, the first its default
            closed: ['name:asc']
      responses:
        '400': { $ref: '#/components/responses/ListQueryRefused' }
components:
  responses:
    ListQueryRefused:
      description: |
        A list query the shared grammar refused (ADR 0089, list sort and filter); `error` is the code, `detail` the
        sentence. `invalid_sort`: a `sort` value the list does not offer, or `sort` sent more than once (`detail`
        lists the offered values, comma-separated, in the list's order). `sort_not_offered`: an offered sort the
        view or filter excludes (its `x-view-sorts`; `detail` names the view). `too_many_values`: more than 25
        distinct values of one repeated filter. `invalid_filter`: a filter value the list does not take
        (`owner=none` beside another owner or a team included). `invalid_<f>_from`, `invalid_<f>_to`,
        `invalid_<f>_range`: a date range that is not `YYYY-MM-DD` or ends before it starts. `invalid_<f>_min`,
        `invalid_<f>_max`, `invalid_<f>_range`: an amount range that is not whole non-negative paise or whose max
        is below its min. `phone_query_too_short` (fewer than 4 digits), `search_query_too_short`,
        `search_query_too_long`; `invalid_cursor`, `invalid_page_size`.
      content:
        application/json:
          schema: { $ref: '#/components/schemas/ErrorResponse' }
  schemas:
    ListSort:
      type: string
      pattern: '^[a-z][a-z0-9_]*(:(asc|desc))?$'
      description: |
        A list's sort (ADR 0089, list sort and filter): `<key>:<dir>`, `dir` `asc` or `desc`; `<key>` alone is the key's
        first offered direction; omitted is the list's default (the first value of its `sort` enum). Each list
        offers a closed set, its `sort` parameter's `enum`; a view served by its own statement offers only its
        `x-view-sorts` entry. The tiebreak is always the id, in the sort's direction. The list answers the sort it
        applied as `sort`. Filters are repeated parameters (`stage=new&stage=won`, at most 25 values); date ranges
        `<f>_from` and `<f>_to` (`YYYY-MM-DD`, inclusive); amount ranges `<f>_min` and `<f>_max` (paise).
```

### 2. Keyset per sort

- **One sqlc statement per offered sort** (the two directions of one key are two statements; one index serves both by a backward walk where the plan gate shows it). Never a dynamic `ORDER BY` or a `CASE` in one.
- **Nulls are a first-class cursor state**, never a placeholder value (no `±infinity`, no year 0001 or 9999 standing for "none" in SQL or in a cursor). A nullable key walks two segments, each its own statement and index: the non-null rows in the sort's order (index `(tenant_id, col, id) WHERE col IS NOT NULL`), then the null rows by `id` (index `(tenant_id, id) WHERE col IS NULL`). Each list documents where its nulls sit for each direction (never contacted: first ascending and last descending, as the oldest; no follow-up, no expiry: last); the null segment is walked first when that end is the start. The reader fills a short page from the next segment and issues the cursor of the last row it returned; a test of each such list pages across the null boundary.
- Text keys are stored lower-cased `COLLATE "C"` generated columns (the `contact_name_key` canon, migration `20261126100033`). Money and quantities are `bigint` paise and units. A derived value (days overdue, achievement %) is never a key: the list sorts by the stored value it derives from (`due_on`).
- **A key holds at most two typed values plus `id`** (temperature rank, then newest: `(rank, created_at, id)`).
- **One index per sort**: `(tenant_id, <sort expr>[, <second>], id)` named `idx_<schema>_<table>_tenant_<key>`; a list with an owner scope also gets `(tenant_id, <owner col>, <sort expr>, id)` for its per-member read (decision 6).
- Every sorted statement binds a keyset bound, the first page included (the receivables canon): the first page is a row comparison against `pagination.FirstPageTime/Num/Text(desc)` and `FirstPageID` (descending) or `FirstPageIDAsc` (ascending), never a `NULL` catch-all on the cursor. The ascending time bound `time.Time{}` is compared with `>=` on the non-null segment's first page only; it never stands for a null.
- **Values a sort needs that a module does not store are stored first**, by in-module projections: CRM keeps `last_contacted_at` and `next_follow_up_at` on the lead (columns written by in-module subscribers, never by the aggregate's update); Inventory keeps `inventory.product_stock_facts` (on hand, earliest expiry of sellable stock, stock value at purchase price) fed by its own stock events. They are eventually consistent (ADR 0041), seconds behind.

### 3. Cursor v2

`pagination.Cursor` carries its version, the sort it was issued for and typed value slots:

```go
type Cursor struct {
	V         uint8     `json:"v"`           // CursorVersion (2), written by Encode
	Key       string    `json:"k,omitempty"` // "<key>:<dir>", "" for a list's single fixed order
	SortValue time.Time `json:"s,omitzero"`  // a time or date value
	Num       *int64    `json:"n,omitzero"`   // a money, quantity or rank value
	Text      *string   `json:"t,omitzero"`   // a text key value (at most MaxCursorText, 1024 bytes: 4 × the longest stored key, 200 characters, plus headroom)
	Null      bool      `json:"z,omitempty"` // the row has no sort value: the walk is in the null segment
	ID        string    `json:"i"`
}
```

`Encode` always writes `v: 2` and returns an error, never a token, for a text over `pagination.MaxCursorText` (`ErrCursorTooLong`: a server fault the handler logs and answers `500`, never a cursor `DecodeFor` would refuse); `BuildPage` hands that error on. One constant caps both sides. `DecodeFor(raw, key, kind)` refuses (`ErrInvalidCursor`, `400 invalid_cursor`) a cursor of another version, of another sort, missing the value its kind needs or holding a value its kind does not; a null-segment cursor holds only `ID`, and only a `Nullable` kind accepts one. An empty `raw` (and the empty object a client may echo) is the first page. `Decode(raw)` is `DecodeFor(raw, "", ValueTime.Nullable())`: the lists on one fixed time order keep their rule that an id alone is the null segment. Pre-launch there is no compatibility shim: a cursor issued before the deploy is refused once and the web restarts the list from its first page.

### 4. Filters on the wire

| Kind | Wire | SQL | Codes |
| --- | --- | --- | --- |
| choice (multi) | repeated `k=a&k=b`, at most `listquery.MaxValues` (25) distinct values; blanks dropped, duplicates folded | `col = ANY($n::text[])`, NULL is off | `too_many_values`, `invalid_filter` |
| date range | `<f>_from`, `<f>_to`, civil dates `YYYY-MM-DD`, inclusive | half-open instants `[from 00:00, to+1 00:00)` on the company's business-day offset (the orders RW2-3 canon), computed by the caller | `invalid_<f>_from`, `invalid_<f>_to`, `invalid_<f>_range` |
| amount range | `<f>_min`, `<f>_max`, non-negative paise integers | `col >= $min AND col <= $max` | `invalid_<f>_min`, `invalid_<f>_max`, `invalid_<f>_range` |
| flag | `k=true` | a literal arm | `false` and blank mean off; anything else `invalid_filter` |
| owner / team | `owner=<membership>` (repeated), `team=<membership>` (one), `owner=none` (unassigned, where the list has a pool; alone) | `owner_col = ANY($members)`, plus the pool arm | `invalid_filter`; replaces CRM's `assignee` and `unassigned` |
| text search | `q` (once), `phone` (once) | a prefix range on a stored key (decision 5) | `search_query_too_short`, `search_query_too_long`, `phone_query_too_short`; sent twice `invalid_filter` |
| record id | `<record>_id=<uuid>` | equality | business records only |

The parser is one kernel leaf, `internal/common/listquery` (stdlib and `pagination` only, no I/O, no module). Every parser of a list's query is a `*ListSpec` method, so it is reached only through the list's registered spec: `ParseSortQuery`, `ParseSortQueryFor` (the only sort entry: a raw-string parse is not exported), `Multi`, `ParseDateRange`, `ParseAmountRange`, `Flag`, `Owners`, `Members` (any other member filter, such as `requester` or `seller`), `PrefixQuery` and `PhoneQuery` (each reads its key from the query, once); no spec-less exported form exists. Each first checks the spec is the sealed instance (below), then that the spec declares every key the parser reads among its `Filters` (a range both of its keys, `Owners` both `owner` and `team`): asked for another key, the handler is out of step with its spec and OpenAPI operation, a programming error and never the client's: like an unsealed spec it panics under tests naming the key, whether the query carries it or not (so the handler's first test fails), and in production answers `listquery.ErrUndeclaredFilter`, never a `*listquery.Error`, which `httpanswer.ListQueryProblem` leaves to the caller's logged 500. `invalid_filter` is only ever a value the client sent that the list does not take (or a key sent more often than once). A query parameter no parser reads is ignored, as before; a failure is a `*listquery.Error` carrying its RFC 9457 code and detail, answered by `httpanswer.ListQueryProblem` (with `invalid_cursor` for a cursor). A list's `ports` package declares its `ListSpec` once (`Key`, `Route`, offered `Sorts`, `ViewSorts`, `Filters`, `PageKeys`), and both its list handler and its export handler parse through it. A range lists both of its keys in `Filters`.

**One list-key namespace.** Every module's `ports.ListSpecs()` and the web-only keys (lists with no Go list route: `targets.targets`, `notifications.inbox`) form one registry, `cmd/internal/listregistry`: the key `<module>.<list>` (the list in snake case) names a list for Go, the web's `ListConfig.key`, saved views and exports. `PageKeys` names the member page-state keys a saved view may store for that list (for example `owner`, `team`, `seller`, `reports_to`): each snake_case and one of the list's own `Filters`, holding membership ids only, never text or a phone (a web-only list declares the filters its page state reads); saved views validate a stored page payload against them; the registry hands `PageKeys()` to Identity's saved views from the composition root, so Identity imports no module; like a parser it reads only live specs (called before `Seal()`, or with a spec changed since, it answers `ErrSpecNotRegistered` and nothing). A report registers in the same namespace as `reports.<kebab-key>` (`reports.sales-by-rep`), through the `ListSpecs()` of the module that serves it, its sorts and page keys declared the same way. Each module registers only keys of its own namespace or `reports`; a key is registered once. A module keeps each spec as one unexported package var in its `ports/listspecs.go` and answers the same pointers from `ListSpecs()` (`[]*listquery.ListSpec`) on every call.

**The guarantee: runtime identity.** cmd/api, the binary that serves lists, calls `listregistry.Seal()` while it builds its server, before a route is registered, which seals every registered spec with `listquery.Seal`: the spec records its own address and a fingerprint of every field (key, route, each sort with its kind, the view sorts, filters, page keys), taken at seal time. Sealing is idempotent for the same instance; it refuses a second instance with a sealed key, a copy and a changed spec, and the registry refuses a `ListSpecs()` that answers new instances on each call. **Only the registry seals:** once it has sealed them, the registry holds listquery's sealed keys (`listquery.SealedKeys()`, a sorted snapshot that hands out no spec and no way to unseal one) to exactly the registered keys, so a spec sealed anywhere else before the server is built (an init, say) was never registered, escaped the key namespace, OpenAPI and saved-view checks, and refuses the start with a panic naming its key; a registered spec left unsealed refuses it too. Specs are sealed only where they are read: cmd/worker reads no list, so it links no module `ports` package (its subscribers live in `ports/subscribers`) and seals nothing; a future worker-side list reader (an async export, say) seals in the worker when it lands, and lifts that rule in the same change. Every parser of a list's query (the sort, filter, range, owner, member and search methods of `*ListSpec`) first checks that the spec is sealed, is the sealed instance (a copy, `exp := *spec` or any value copy, is refused) and still has its fingerprint (a change after the seal is refused). A refusal panics under `testing.Testing()`, naming the key and the reason (unsealed, copied, mutated), so any test that touches such a path fails; in production it is `listquery.ErrSpecNotRegistered`, never a `*listquery.Error`, so `httpanswer.ListQueryProblem` leaves it to the caller, which logs it and answers 500 (as `pagination.ErrCursorTooLong`). The check is an address compare and a fresh hash of the fields on every call (so a write through a shared slice or map is caught at the next parse), no allocation (about 0.3 µs).

**The syntactic lint** (`TestArch_EveryListSpecsIsRegistered`) adds what a parser proves without types:
- **Only the registry seals.** Among production sources only `cmd/internal/listregistry/registry.go` names `listquery.Seal`, called or taken as a value, under any import name or a dot import; a kernel package and a module's own `listspecs.go` are not exempt. Tests may seal what they need, each under a key of its own per run (the seal is process-wide, and `go test -count=N` re-runs a test in the same process).
- **Specs are declared in one place.** A spec type is `listquery.ListSpec` (under any import name or a dot import), a pointer to it, a slice, array or map of them, or a type the same package declares over one. A composite literal of a spec type, `new(listquery.ListSpec)`, a var declared with a spec type (a zero value filled later included), a struct field of one and a type declared over one appear only in a module's `ports/listspecs.go`, a kernel package under `internal/common` or the registry file.
- **A `listspecs.go` exports nothing but `func ListSpecs`** (no exported var, const, func, type or alias), and no other file declares a spec value. Another file of the ports package can still hand on the pointer it reaches (`var Leads = leads`), and `listregistry.All()` and `WebOnly()` answer the sealed pointers: each is the sealed instance: its query is parsed only through the checked parsers and its page keys leave only through `PageKeys()`, a direct field read through it is unchecked, and a write through it is refused as mutated at the next parse.
- **Every module's `ListSpecs()` is called by the registry.**

With the OpenAPI `x-list-key` rule (§1) that is the whole static part.

**Not covered.** A path that parses through an unregistered, copied or changed spec and that no test runs fails at its first use in production (a logged 500), not in CI. The startup check sees only what was sealed before the server is built: a spec sealed later (in a handler's constructor or at a request) is kept out by the lint alone, and refused by the next server built in the same process (every e2e test builds its own). The lint does not see a spec built, held or sealed through a type alias or definition declared in a kernel package or the registry file and used elsewhere, through a var whose type is inferred from a call (`s := tablehttp.SummarySpec(…)`), in a generated or integration-tagged file (the walker skips them), or by reflection; each still meets the runtime check.

The codes, exact: `invalid_sort`, `sort_not_offered`, `too_many_values`, `invalid_filter`, `invalid_<f>_from`, `invalid_<f>_to`, `invalid_<f>_range`, `invalid_<f>_min`, `invalid_<f>_max`, `phone_query_too_short`, `search_query_too_short`, `search_query_too_long`, `invalid_cursor`, `invalid_page_size`, and the existing `customer_query_too_broad` (Orders) for a customer name search that resolves too many customers.

### 5. Search

New searches are **prefix ranges over a stored `COLLATE "C"` key**: `key >= lower(q) AND key < lower(q) || chr(1114111)`, the only form an index serves behind row-level security. Kinds: name (the lower-cased trimmed name), number (a document number as printed, upper-cased), phone (the 10 national digits, `right(phone_e164, 10)`: 10 typed digits are an exact match, 4 to 9 a prefix, fewer `phone_query_too_short`), GSTIN (exact, upper-cased). A list whose party lives in another module (orders by customer) resolves the text through the owner module's directory port into at most 500 ids, then `= ANY` (the existing `customer` filter canon, refused with `customer_query_too_broad` past that).

### 6. Owner, team and scope

`leadscope.Scope.Narrow(requested []string, unassigned bool) (members []string, pool bool, restricted bool)`: the requested owners (the `owner` values and the `team` member's subtree, read through the module's `TeamReader`, leavers included; the two are a union) intersected with what the caller may see. `pool` only for a caller who sees unassigned leads and asked for them. A filter is always a restriction, even for a caller who sees everything. An empty intersection with no pool answers an empty page (member ids are not records: no 403, no 404), never the whole company. A restricted read of the **leads list** runs the sorted statement **once per member** (`owner_member`, one short read bounded by that member's own index range, never the company), merges the pages in the adapter and trims to the page size; all the reads of one page run in one `REPEATABLE READ`, read-only transaction (`JoinTxPgxTenantSnapshot`), so a lead reassigned between two member reads is neither shown twice nor skipped. This replaces the `LATERAL` merge this section first proposed (the `ListConsignmentNotesPageOfLeads` canon): the generated statements are the same for a company read and a member read, and the plan gate holds each member read to its index. The cost grows with the team, and is the price of that simplicity: measured on a 10 000-lead company, a team of 200 members and 200 rows is 200 statements in 0.26 s for `created`, 390 to 400 statements in 0.36 to 0.40 s for `last_contacted` and `next_follow_up` (a nullable sort reads a member's null segment too). A team much larger than that is the case for the `LATERAL` statement; it is not built until a company needs it.

A **city or a stage filter** on the leads list reads its own index range in the sort's order (fix wave 3): the filter's column is the second column of each sort's index, `(tenant_id, city_key | stage, <the sort's key…>, id)`, so a page of any sort under one city or one stage is the first rows of a walk under the limit and sorts nothing, and the plan gate holds every sort (each null segment included) against one city and each of the six stages. Several cities (at most 10: `too_many_values` past that, the list framework's refusal for a filter with too many values) are read **one city at a time and merged**, as the members are, and several stages with no city likewise one stage at a time; across owners and values the reads multiply (assignees × cities), each one short. A stage beside several cities stays a residual of each city's range. Indexes: 7 per filter, 14 on `crm.crm_leads` (created: the existing city index and `idx_crm_leads_stage_created`; last contacted and next follow-up: two each, the called leads and the null segment, partial like the company's; name; temperature), 13 of them new in `20261224020001`, and the lost-leads partial index of the previous migration dropped (the stage index serves it); no sort's key is a prefix of another's, so none is shared (created ascending and descending share one: a btree is read either way). The customers' partial index (`stage = 'converted'`, `?missing=`) stays beside the stage-created index: it is the smaller index of the same order, which the planner reads when the view's own filters price the result low. **Write cost:** a lead insert writes 12 more index entries than before; an update of `city`, `stage`, `last_contacted_at`, `next_follow_up_at`, `contact_name_key` or `temperature_rank` rewrites that column's entries in 2 indexes (one city, one stage) and, as before, is not a heap-only update. The indexes are built in the migration's transaction under `lock_timeout`, as every migration of this repository builds them (none uses `CONCURRENTLY` or `NO TRANSACTION`, and no table carries the `arch-test:hot-table` mark the concurrency gate reads); a first production deploy on a large `crm_leads` builds them off-peak.


The **follow-ups list** is bounded by the page, not by the company or the team (fix wave 2). A reminder carries the owner of its lead as a read-model column, `crm.reminders.lead_owner_membership_id` (NULL = the pool): a projection like the lead's `next_follow_up_at`, not reminder state, so the reminder aggregate never reads or decides on it. Two writers only: the create handler writes it from the lead it has locked, and a subscriber of `crm.lead_assigned.v1` (the one event that changes a lead's owner: a single assignment, a bulk call, a hand-over and an owner claim all raise it; a lead never returns to the pool) sets it on that one lead's pending reminders from the lead's **current** owner read in the statement, so a late, repeated or reordered delivery writes the same value (registered replay-safe; one lead per message and transaction). The subscriber updates the lead's pending reminders in one statement, which the one-aggregate-per-transaction rule allows because the column is a projection and the reminders and the lead are one module and one schema. Two partial indexes on pending reminders serve the seeks: `(tenant_id, due_at, id) WHERE lead_owner IS NULL` (the pool) and `(tenant_id, lead_owner_membership_id, due_at, id)` (an owner). A scoped read is one seek per member whose leads the scope holds and one for the pool, each with the limit, merged by due time and id with the limit once more outside, in one `REPEATABLE READ` snapshot; a read that names owners (the `team` filter, reminders assigned to them) is one seek per owner on the assignee index; no scope and no owner is the company's one seek. **Who may see a row never rests on the projection, which lags by seconds:** the merged page's leads are then checked against the caller's real scope on the leads themselves, by primary key, in a second statement of the same snapshot; the rows that fail are dropped and the page is refilled from the cursor, at most 3 rounds, and a page left short still carries the next cursor (a client follows the cursor, not the page length). Measured on one company of 100 000 pending reminders over 500 leads, a 200-member team and 3 pool leads (600 reminders, due last): each member's seek reads 51 rows and touches 52 to 53 buffers, the pool's 51 rows and 29 buffers (the shape this replaces read the whole pending set, 82 342 buffers for 3 rows, and the team page was 204 to 404 statements in 1.2 to 1.7 s, quadratic in the team); a page of the whole 200-member team and the pool is 202 short statements in about 0.37 s on local hardware, linear in the team. A member the planner prices at a few dozen pending reminders may be read whole and sorted (the bitmap path): that is the member's own few, never more. Lists whose records are linked to leads and not owned (receivables, orders by customer) take owners as lead ids from CRM through the existing lead-scope bridge (`cmd/internal/bridges/lead_scope.go`).

Two accepted limits of the follow-ups list, noted after the second review (fix wave 2). **A short page's cursor may name the last row read, which the caller may not see** (the scope check dropped it): the cursor is not signed, so it reveals that row's id and due time, and nothing else. Accepted, because ids are opaque and no content leaks; revisit if cursors become signed framework-wide. **A `types` filter on an owner arm reads beyond the page**, by the share of other types in that owner's pending reminders: this is the measured exception to "bounded by the page"; the unfiltered arms stay one seek of the limit.

### 7. Plan gates

Per offered sort (and per null segment), one `pgtest.SortGate` row: the shipped statement, the reader's plan modes, the data shapes (an empty filter set and each filter the list marks selective), the exact index set, no `Seq Scan`, and an exact count of `Sort` nodes (`WantSorts`, default 0; a read that sorts anything (a nullable segment of one member) states its count and the bound of rows its sort can see, `SortBound`; there is no boolean bypass). A reader that runs `pg.Transactor.JoinTxPgxTenantCustomPlans` is gated under the custom plan; every other reader, the all-tenant scans included, under custom and generic. Seeded big companies (at least 10 000 rows) sit beside a 5 000-company `pgtest.Tail`. No hints, no `enable_*` switches and no statistics-only fixes; fixtures build only reachable states.

### 8. Later

Counts add `count` capped at 1 001 through the same index (one statement per list). Bidirectional paging stays out (ADR 0038).

### 9. Export and reports

A list's export route and the reports framework parse through the list's `ListSpec` and run the same sort statements with the exporter's page size. Whichever lands second moves the other's parse into the shared `ListSpec`.

## Consequences

- A list's sort menu, filter bar and error handling are one contract for every module; a module rollout is a `ListSpec`, its statements, its indexes and one gate table.
- One statement and one index per sort costs write amplification and generated code; the plan gate keeps each one honest, and a sort nobody asked for is not offered.
- In-flight cursors die at the deploy that ships cursor v2; the web restarts the list once (pre-launch).
- A nullable key costs a second statement and a partial index per direction; in exchange the cursor stays typed and no sentinel ever reaches a row.
- Owner filters never widen a read: a filter naming someone outside the caller's scope silently drops them.

## Alternatives considered

- **A dynamic `ORDER BY`, or a `CASE` over the sort inside one statement.** Refused: sqlc cannot generate it, the planner gets no index order, and every page sorts the whole company.
- **Offset paging.** Refused by ADR 0038 (drift on insert, O(offset) scans).
- **Trigram or `ILIKE` search behind RLS.** Measured: a bitmap scan of the company. Kept only as a measured fallback for a search no stored key can serve.
- **One index per filter combination.** Refused: the combinations explode. Residual filters under custom plans are gated instead.
- **Sentinel values for nulls** (`±infinity`, year 0001 or 9999). Refused: `time.Time` cannot hold an infinity, a sentinel is a value a row could hold, and an ascending first page bounded outside the sentinel skips the null rows.

## Fitness function

- `TestDecodeRejectsATamperedCursor` (`internal/common/pagination`): a cursor this API did not issue is `ErrInvalidCursor`, never a 500.
- `TestDecodeFor_RefusesAnotherSortsCursor`, `TestDecodeFor_RefusesAVersionOneCursor`, `TestDecodeFor_RefusesMissingOrForeignValue`, `TestDecodeFor_RoundTripsANullRow`, `TestDecode_KeepsTheNullableTimeRule`, `TestDecodeFor_RoundTripsTheLongestMultiByteKey`, `TestEncode_RefusesATextOverTheCap` (`internal/common/pagination`): cursor v2 refuses another sort's, a pre-v2 and a tampered cursor; a null row is a cursor state only a nullable kind takes.
- `TestParseSort`, `TestParseSortFor`, `TestParseSortFor_ABareKeyTakesTheViewsDirection`, `TestParseSortQuery`, `TestListSpec_TheQueryFormsAreTheOnlySortEntry`, `TestMulti`, `TestParseDateRange`, `TestParseAmountRange`, `TestFlag`, `TestOwners`, `TestMembers`, `TestPhoneQuery`, `TestPrefixQuery`, `TestSearch_ARepeatedKeyIsRefused` (`internal/common/listquery`): the grammar and its exact codes; `TestFilters_AnUndeclaredKeyIsAProgrammingError`, `TestFilters_InProductionAnUndeclaredKeyIsAnError`: a parser asked for a key its spec does not declare panics under tests and answers `ErrUndeclaredFilter` (a 500) in production; `TestFilters_OnlyASpecReadsTheQuery`: no exported function but a `*ListSpec` method takes the query (a `url.Values` or an `http.Request`, under any import name or a local type), each such method runs the seal check before its first use of the query (or hands the query first to a receiver method that does), and every other exported `*ListSpec` method checks the seal too (the sort values a refusal lists are unexported); its fixture proves each skip is reported; `TestArch_KernelLeavesArePure` holds `listquery` a kernel leaf.
- `TestNarrow_OutsideScopeIsDroppedAndEmptyStaysRestricted`, `TestNarrow_PoolOnlyForTheUnassignedReader`, `TestNarrow_OwnerAndTeamAreAUnion`, `TestNarrow_LeaverInTheTreeIsKept` (`internal/common/leadscope`): an owner filter never widens a read; an empty intersection is an empty page.
- `TestListQueryProblem_AnswersCodeAndDetail`, `TestListQueryProblem_CursorIsInvalidCursor` (`internal/common/httpanswer`): every refusal is answered with its own code; `TestSortGate_FailsOnASeqScanAndOnAnotherIndex` (`internal/common/pgtest`, integration): the per-sort plan gate refuses another index, a Seq Scan, an uncounted Sort and a counted one with no stated bound.
- `TestListSpecs_MatchOpenAPISortEnums` (`cmd/internal/listregistry`): every routed spec is its OpenAPI operation's `sort` enum (in order, the default first), `x-view-sorts`, `x-list-key` and filter parameters; every `x-list-key` has a spec; `x-web-only-lists` is the web-only keys. Its fixture proves each drift fails. `TestListSpecs_ListOperationsUseTheSharedComponents` holds every list operation to the shape of §1 (`allOf` with `ListSort`, `400` `ListQueryRefused`) and the two components to existing exactly when a list uses them.
- `TestListSpecs_KeysAreUnique`, `TestListSpecs_AReportKeyRegisters`, `TestListSpecs_PageKeysAreTheListsOwnFilters`, `TestPageKeys_RefusesASpecNotLive` (`cmd/internal/listregistry`), `TestValidKey` (`internal/common/listquery`): one namespace, each key well formed (a report's `reports.<kebab-key>`), in its module's namespace, registered once; page keys snake_case and the list's own filters, answered only from live specs.
- `TestSeal_AnUnsealedSpecIsRefused`, `TestSeal_ACopyIsRefused`, `TestSeal_AMutationAfterSealIsRefused`, `TestSeal_ASealedSpecIsAccepted`, `TestSeal_ADuplicateKeyIsRefused`, `TestSeal_InProductionARefusalIsAnError`, `TestSeal_SealedKeysIsASnapshot` (`internal/common/listquery`): runtime identity, each refusal by its reason, the panic under tests and `ErrSpecNotRegistered` in production; `BenchmarkSealed` measures the per-call check; `TestListQueryProblem_OtherErrorsAreNotMine` (`internal/common/httpanswer`) leaves `ErrSpecNotRegistered` to the caller's 500. `TestSeal_EveryRegisteredSpecIsSealed`, `TestSeal_RefusesWhatCannotBeLive`, `TestSeal_RefusesASpecSealedOutsideTheRegistry` (`cmd/internal/listregistry`): the registry seals every registered spec, refuses a fresh-per-call `ListSpecs`, a duplicate key, a key sealed outside it and a registered spec left unsealed (over fake modules and a seal of their own, so the process-wide one holds only the real registry). `TestPublicServer_SealsEveryListSpec`, `TestPublicServer_RefusesARegistryThatCannotSeal` (`cmd/api`): the API seals every registered spec before it serves, and panics naming the list when a spec was sealed outside the registry or a second instance holds a registered key (each in a child process: the seal is process-wide). `TestArch_WorkerLinksNoPortsPackage`: cmd/worker links no module `ports` package, directly or through another package (a module's `ports/subscribers`, `cmd/internal` and the library packages under `api` and `scripts` included; its import graph skips generated and integration-tagged files, which `go list -deps ./cmd/worker` would show).
- `TestArch_EveryListSpecsIsRegistered`: every module's `ports.ListSpecs()` reaches the registry; only the registry file names `listquery.Seal` among production sources; a `ListSpec` literal, `new`, var, struct field or type only in a module's `ports/listspecs.go`, `internal/common` or the registry file; a `listspecs.go` exports only `ListSpecs`. `TestListSpecs_ASortParameterNeedsAListKey`: no operation offers a sort without a list key.
