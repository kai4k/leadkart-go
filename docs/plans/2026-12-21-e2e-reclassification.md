# cmd/api test reclassification

Owner decision, 2026-12-21: E2E means a multi-step journey through the wired stack.
A test that drives one route and asserts one response shape is a **ports** test
(`internal/<module>/ports/*_test.go`, in-process handler + fakes, no database). A
test of one rule with no HTTP at all is a **unit** test. A test of wiring that no
user journey reaches — a rate layer, an audit feed, a replica, the outbox, the
operator-scope matrix — stays in `cmd/api` but is named for what it proves.

Four read-only audits read 238 of the `cmd/api` files and counted ~756 `Test`
funcs in them. The table below partitions **that audited subset**, not the
package. Measured 2026-12-22: `cmd/api` holds 258 `_test.go` files and 826 tests
(`go test -tags integration -list '^Test' ./cmd/api/`). The two figures are 20
files and 70 tests apart and this document cannot reconcile them, so read the
slice counts as the audits' coverage and **not** as a partition of `cmd/api`;
Wave 3 re-measures before it moves anything. Result:

| slice (files) | keep (journey) | ports | unit | needs-server |
|---|---|---|---|---|
| 1–60 | 122 | 44 | 0 | 18 |
| 61–120 | 54 | 79 | 1 | 39 |
| 121–180 | 136 | 58 | 0 | 5 |
| 181–238 | 82 | 79 | 2 | 37 |
| **total** | **394** | **260** | **3** | **99** |

Target: `cmd/api` holds the ~394 journeys plus the 99 wiring tests under honest
names; 263 funcs move out. Each move is a rewrite — the destination suite runs
handlers against fakes, not against a real server and database — so a move keeps
the assertions and drops the plumbing.

## Order of work

All four steps were executed in order on 2026-12-22 and **every one of them
produced no move**. The plan's move list was written from names and call sites;
the waves before this one had already re-homed what moves, and what is left at
each of these names is the composed-server proof that cannot be pushed down. The
evidence is in "Batch 1 — judged 2026-12-22" and "Batches 2–4 — judged
2026-12-22" below. Read those before re-opening a step here.

1. **Mechanical first** (one route, one shape, no state transition): the list
   grammar files, the `mutation_*` write-body ↔ read-body pairs, the
   `humantext` refusals, `login_attempts_left`, the `inventory_*` contract files,
   the `slug_lookup` five, the `receivables_*` filters. — **judged: no move.**
   The grammar already sits at `app`/`ports`; the residue is live-only.
2. **Field-error and authz tables** (422/403/404 mapping on one route). —
   **judged: already re-homed.** The ports tier holds 411 test functions,
   including the whole field-error and authz family
   (`OrdersHTTP_MissingFieldProblem`, `OrdersHTTP_MalformedIDsAnswerInvalidID`,
   `MapCreditWrite_EveryRefusalIsTyped`, `CorrectionErrors_UnsetFieldIs422`,
   `CrmWrites_NULInTextIs422WithAFieldCode`,
   `Documents_OutOfScopeIs404AndRendersNothing`, `DecodeStrict_*`).
3. **Rate and scope tables** (`CreateUser_TheBudgetIsTheActingPersons`,
   `Refresh_TheBudgetIsTheSessionsNotTheAddresss`, the impersonation scope
   refusals) — the module's `ports` suite or `internal/common/httpmw`. —
   **judged: no move.** Both live in `cmd/api/login_limit_e2e_test.go`, and both
   are two-company journeys through the real chain and the production Argon2
   gate (one company's owner over budget answers 429 while another company's
   owner adds a member). The pure rate logic is already in
   `internal/common/httpmw` (`ratelimit_test.go`, `route_ratelimit_test.go`,
   `chain_test.go`, `account_ratelimit_test.go`), which holds no test of either
   name.
4. **Wiring renames** in place (`*_e2e_test.go` → names that say rate, audit
   feed, replica, outbox, scope matrix). — **done, and bounded.** Twelve files
   carry `_wiring_test.go`/`_safety_test.go`. Three helper-only files were
   renamed on 2026-12-22 (below). The rest stay, per the rejection table's own
   findings and the fixture-keying constraint.

## Destination suites

- `internal/identity/ports` (established: `package ports_test`, fakes, no DB)
- `internal/{platform,orders,purchase,inventory,crm,tasks,dispatch,documents}/ports`
- `internal/common/{audit,httpmw}` for the audit-row and rate-layer proofs
- unit: `internal/purchase/...` (bill money math), `internal/tasks/...`
  (bridge membership rule), `internal/identity/...` (known-browser digest key)

## Move list

### slice 1–60 → ports

`WhoMayResetAPassword`, `WhoMayChangeAMembersSignIn`,
`AnExpiredTemporaryPasswordIsRefusedWith403`, `WhoMayReactivate`,
`ExpiredToken`, `SessionRevokeBlocked`, `Auth_NoToken_Returns401`,
`EmailLinkRoutesAreGone`, `Impersonation_RejectsShortReason`,
`ChangePassword_RejectsWrongCurrent`, `PlatformOperator_ListsAllTenants`,
`PlatformStats_ReflectsState` → identity · `AClientPriceIsRefused_TheMasterPricesTheLine`,
`ATypedRate`, `PricingRules`, `TheRoutesNeedAnApprovalsPermission`,
`BulkApprove`, `SecondTokenPaymentIsRefused`, `PaymentsRouteRefusesToken`,
`CreditNotesCappedAtInvoice`, `TextOverItsDatabaseLimitIs422`,
`Customers_Filters` → orders · `WritesReplayOnce`, `UploadCommitNeedsCommandID`,
`Marketplace_*` (browse/purchase/checkout refusals) → platform ·
`ZeroGSTRateIsKept`, `PublicMovementRouteRefusesReservationAndRelease`,
`HSNRule`, `LimitsCountCharactersNotBytes`, `BatchFill_FillsWhatTheImportLeftMissingOnce`
→ inventory · `TextOverItsDatabaseLimitIs422`, `ListConsignmentNotes`,
`ViewSorts`, `AManualNoteCarriesItsOrdersCustomerLead` → dispatch ·
`RefusalsNameTheSettingWithStableCodes`, `OnlyTheAdminTierChangesThem`,
`GSTRateListStartsEmptyAndDeactivatesNeverDeletes`,
`APrefixTheInvoicesPrintedIsRefusedForCreditNotes`,
`EditingAGSTRateNeedsTheTaxPermission`, `BodiesAreStrict` → companysettings ·
`CreateAndEditCustomerMaster`, `TodayOverdueUpcoming`,
`LeadList_FiltersSortsAndCursorKey`, `Reminder_RescheduleAnswersTheRowAndReplays`
→ crm · `NULInTextIs422NeverA500` → the owning module of each route.

### slice 61–120 → ports

`documents_*` (7) · `DrugSchedule_ClassWritesNeedTheTaxManagePermission` →
platform · `Login_Locked*`, `Login_RequiredCaptcha`, `Login_CaptchaOffChangesNothing`,
`Login_RefusalCountsDown*`, `Login_MalformedEmail*`,
`Login_NoMembershipRightPassword*`, `Login_TerminalPerson*`,
`FullReplaceBodies_OmittedFieldIsRejectedAndNothingChanges`,
`HumanText_*` (5), `C1_OverridesAreShownOnly*`, `C3_MemberSearch`,
`C4_UsersListStatusFilter`, `I1_RefreshKeepsTheFamilyClaim`,
`I5_NamesAreStoredTrimmed`, `I7_ImpersonationReasonIsMeasuredAfterTrimming`,
`C7_I6_InvalidEmailNamesItsField`, `M1_ProfileFieldsAreCapped`,
`GSTPANMismatchNamesItsField`, `FixRound2_*` (2), `Identity_ViewSorts`,
`Impersonation_*` (4), `MemberPicker_*` (2), `MembershipCommands_ActOnlyDownTheLadder`,
`Overrides_DuplicateRevoked*`, `CreateUser_TheBudgetIsTheActingPersons`,
`Refresh_TheBudgetIsTheSessionsNotTheAddresss`,
`ChangePassword_IsLimitedPerPerson` → identity · `HomeSummary_*` (2) → home ·
`Inbox_AnotherCompanysRowIsNotFound` → imports · `inventory_contract_*`,
`Inventory_*`, `BatchRegister`, `BulkProducts`, `MovementRegister`,
`BatchCorrection_BeforeAndAfterUse`, `Inventory_RetiredFieldsAreRefused`
→ inventory · `Marketplace_*` (10), `Entitlement_*` (3) → platform ·
`KnownBrowser_TheDigestFollowsTheLockoutKeyNotTheSigningKey` → identity (unit).

### slice 121–180 → ports

`mutation_dto_*` + `mutation_view_gate` (12) — each asserts a write body equals
the same resource's `GET` body · the list-grammar files (`orders_list`,
`orders_list_w3`, `orders_quotations_list`, `orders_approvals_list`,
`orders_deposit_slips_list`, `orders_view_sorts`, `page_size`,
`permission_request_history`) → their module's suite.

### slice 181–238 → ports

`preferences` (4) · `platform_tenants_page` · `purchase_bill_cancel` (2) ·
`purchase_bill_charges_MismatchAnswersComputedParts` ·
`purchase_credit` (4) · `purchase_e2e` (4) · `purchase_import_credits` (2) ·
`purchase_itc04_export` (5) · `purchase_list_filters` · `purchase_personas` (2)
→ purchase · `receivables*` (3), `sales_targets` (2) → orders ·
`RegisterTenant_*` (2), `RoleEdits_ReLevelCannotInvertAReportingLine`,
`SavedViewWritesReplay`, `SessionRevoke_*` (2), `slug_lookup` (5),
`team_import` (5), `tenants` lookup/version/activation (8), `users_search`,
`tenant_default_policy` → identity/platform · `search_categories` (2),
`supply` (7) → platform · `suppliers_bulk` (3) → purchase/imports ·
`tasks_list` (2) → tasks · `ratelimit` (2) → `internal/common/httpmw` ·
`write_audit` (4) → `internal/common/audit` · unit:
`purchase_bill_charges_WithFreightDiscountAndTCSMatchesInvoice`,
`TestCreateWorkItem_InactiveAssigneeAccepted`.

### stays in cmd/api, rename to say what it proves

`platform_route_gates` (5), `platform_tenant_wiring`, `Receivables_Review*`,
`refresh_grace_client_StoresAnHMACAndNullBindingIsStrict`,
`retained_data_RemovedErasureRoutes_AreGone`,
`search_categories_CacheDoesNotCrossCategories`, `security_stamp_invalidation`,
`supply_DoNotContactFollowsTheNumber`, `team_import` budgets/retry,
`tenant_default_policy` defaults, the whole operator-scope matrix
(`tenant_scope`, `tenant_scope_matrix`, `tenant_scope_policy`,
`tenant_scope_security` — 18 funcs), `write_audit` foreign-scope and
refused-impersonation, `audit_actor*`, `audit_support`, `catalog_bulk`,
`customers_bulk`, `data_completeness`, `company_settings_replicas`,
`dispatch_missing_field` (1 each), `impersonation_store_pg` (3),
`import_conformance` (5), `join_race`, `known_device_lock_order`,
`late_event_replay`, `membership_row_lock` (5), `login_limit`, `login_parity`,
`membership_concurrency`, `home_perf`, `tenant_scope_*`, `account_recovery_budgets`,
`inventory_corrections` replay, `platform_route_gates`.

Name shape: `<subject>_wiring_test.go` or `<subject>_safety_test.go` with a
godoc line saying which layer it proves (`rate layer`, `audit feed`, `replica`,
`outbox`, `scope matrix`).

## Test data

`internal/common/faketest` (`gofakeit` + a per-test UUIDv7 token) exists and is
the target for every fixture value, **and the migration to it is unfinished** —
this section does not claim otherwise. Measured 2026-12-22 it has exactly one
importer, `cmd/api/cross_tenant_e2e_test.go` (the `fixtureFakers` map, keyed by
`t.Name()`); the 2026-12-22 audit counted 164 `cmd/api` files still hand-rolling
their fixture values. So today a reader must not assume a test's names,
addresses, passwords, mobiles or reasons are generated — only the tests that
reach `fixtureFakers` do. Wave 3 finishes the conversion.

Where it *is* in use: values a unique constraint sees carry the per-test token,
because the test server's databases outlive one run. A test that needs a pinned
value passes it itself, deliberately.

## Run shape

`cmd/api` is one package and one test binary; CI slices it 12 ways (race
detector, 15-minute ceiling each) because it holds the whole end-to-end suite.
After this reclassification it holds ~394 journeys, and the slices are
re-measured from the new count. Local `task test:int` no longer forces `-p 1`:
packages share the permanent server, whose template builds serialize on an
advisory lock.

## Judged when the move was attempted (audit entries rejected)

The move lists above were written from names and call sites. Working them one file
at a time, several entries turned out to be wrong, and the test is right where it
is. Each rejection is recorded here so the next reader does not re-open it.

| Audited as | Judged | Why |
|---|---|---|
| `batch_fill` → ports | stays | the 409 it asserts needs a real trigger; fakes cannot raise one |
| `inventory_batch_register` → ports | stays | real SQL ordering and cursor behaviour; the ports suite only parses the query |
| `task_members_states` → unit | stays (already honestly named) | the bridge over the reporting-tree reader against real SQL, three member states; a ports suite has no DB, and creating the members needs the wired server |
| `slug_lookup`, `humantext` → fakes | stays | forging the authz and 422 facts with fakes would prove less than the real route does |
| `write_audit`, `audit_actor*`, `audit_support` → avoid renaming | journeys, keep `TestE2E_` | a command, its outbox event, the router and the audit feed are a multi-step journey, not wiring |
| `company_settings_replicas` → replica wiring | journey, keep | the command, the forwarder, the router and the replica read |
| `security_stamp_invalidation` → wiring | journey, keep | the password change, the subscriber and the 401 on the old stamp |
| `dispatch_missing_field` → wiring | journey, keep | the CRM patch, the order, the dispatch refusal |
| `ratelimit_e2e_test.go` | renamed `ratelimit_wiring_test.go` | the rate rules are proved in `httpmw/chain_test.go`; only the wired Postgres store is new here. The file also holds one journey (two tenants, one replay), which keeps its `TestE2E_` prefix |

### Batch 1 — the "mechanical first" list, judged 2026-12-22

Order-of-work step 1 was executed first, as written: all 22 files it names — the
eight list-grammar files, the four `mutation_dto_*`, `mutation_view_gate`, the
three `inventory_contract_*`, the four `receivables_*`, `login_attempts_left`,
`page_size`, `permission_request_history` — were read function by function
against every cheaper suite that could hold the same assertion (each module's
`app/...`, `ports/...`, `internal/common/listquery`, `pagination`, `httpanswer`).
**All 22 build the live Postgres fixture and the composed server.**

| file (`cmd/api/`) | judged | why |
|---|---|---|
| `orders_list_*`, `orders_quotations_list`, `orders_approvals_list`, `orders_view_sorts` | stays | the parse grammar is already in `internal/orders/ports` (`TestParseOrderList_W3`, `TestParseQuotationList_W3`, `TestParseChequeList_W3`, `TestParseApprovalList_RequesterIDsAreCanonical`); what remains live here is real sort ordering over seeded rows, filter effects, and codes no ports test exercises (`invalid_placed_to`, `invalid_page_size`, `invalid_placed_range`, the approval `box`/`kind` parse) |
| `orders_list_e2e_test.go` · `TestE2E_OrdersList_TenantScopeAndPermissions` | stays | RLS isolation, `X-Tenant-Id` ignored for a member, member-without-role 403 and anonymous 401 on these two routes. No ports test asserts a 403 on `/orders/orders` or `/orders/quotations` at all |
| `orders_deposit_slips_list` | stays | no ports parse test exists for deposit slips; the app-level test covers sort binding and paging only. The whole filter and error table is live-only |
| `mutation_dto_modules` | stays | order `confirm` and receipt cancel answer through `writeOrderResult`/`answerReceipt`, which no ports test compares to their GET; the quotation and task halves are already covered by `orders/ports/write_answer_test.go` and `tasks/ports/write_answer_test.go` |
| `mutation_dto_users`, `mutation_dto_roles`, `mutation_dto_tenants_persons` | stays | no identity ports test compares a write body to a GET body — nothing references `writeUserResult`, `answerRole`, `writeTenantResult`, `writePersonResult` or `writePermissionRequestResult`. Deleting these would lose the ADR-0074 resource-level invariant; `httpanswer.TestMutation` pins only the generic rule |
| `mutation_view_gate` | stays | the generic gate-denies-204 is in `httpanswer/answer_test.go` and `crm/ports/write_answer_test.go`; identity's self-or-view gate, the override composition and the RLS behind it need the composed server |
| `inventory_contract_batch_stock`, `inventory_contract_form`, `inventory_contract_stock` | stays | the app/domain half is already in `inventory/app/command` and `inventory/ports`; the HTTP status mapping, the `/movements` read-back, the bucket arithmetic and `earliest_expiry` are real SQL. `TestE2E_Inventory_ProductCategories` has no cheaper home at all — only the DB-backed `product_category_reader_integration_test.go` |
| `receivables_e2e_test.go`, `receivables_review`, `receivables_round3`, `opening_receivables_bulk` | stays | command rules already in `orders/app/command` (`cheque_commands_test.go`, `receivable_commands_test.go`, `record_receipt_test.go`, `credit_gate_test.go`, `deposit_slip_commands_test.go`) and the list grammar in `orders/ports`; the residue is wire codes, peer-scope 404 through the composed chain, the event-driven `token_paid` resolution, and the outbox→`imports.inbox_rows` projection |
| `login_attempts_left` | stays | the countdown is in `identity/app/command/login_enumeration_test.go` and `login_suspended_test.go`; only the wire mapping (401 + `attempts_left`, 423 lock, 403 `account_suspended`) is live-only, and no in-process identity login-handler test exists to hold it |

Aggregate over the 40 test functions in those files: **0 covered, 36 partial, 4
not covered.** No file can be deleted or moved without losing an invariant.

The premise of order-of-work step 1 does not survive contact with the files, and
the reason is structural rather than incidental. The plan assumed the route-shape
grammar was sitting in `cmd/api` waiting to be re-homed. It is not: the shared
grammar already lives one tier down, in each module's `app` and `ports` suites,
put there by earlier waves. What is left in `cmd/api` is exactly the residue that
cannot be pushed down — the HTTP status mapping, real SQL ordering and row
selection, RLS isolation, the composed middleware chain, and the outbox
projection. The ports harness (`routedAs(t, app, tid, perms, method, target,
body)` in `internal/orders/ports/receipts_http_test.go:60`) can absorb the
status-mapping slice for identity, orders and inventory, but only by writing new
tests that do not let the live ones go — so it buys no deletion, and the honest
call is not to write it.

Two constraints the rename pass must respect, neither of which this document
recorded:

- `rawSQLInTestsAllowList` in `internal/architecture/test_parity_arch_test.go` is
  a `path → exact literal count` map naming these `cmd/api/*_e2e_test.go` paths,
  and Wave 2 gave it `requirePathsExist`. **Any rename here must update that map**
  or the arch suite fails on a path the repo no longer holds.
- `mutation_view_gate_e2e_test.go` defines `writerWith` and `want204`, which
  `cmd/api/purchase_personas_e2e_test.go` and `cmd/api/sales_targets_e2e_test.go`
  also call. It cannot move or be deleted without relocating them.

The naming checklist below also contradicts the rejection table above it on three
rows: `security_stamp_invalidation` and `task_members_states` are listed for
renaming here and marked "stays" above, and the three helper-only files
(`authority_attacks_world`, `home_perf_approvals`, `owner_helpers`) hold no test
function to name a family after. Resolve those before running the pass.

### Batches 2–4 — judged 2026-12-22

**Batch 2 (field-error and authz tables): already re-homed.** The ports tier
holds 411 test functions, and the whole 422/403/404 mapping family is among them
— `OrdersHTTP_MissingFieldProblem`, `OrdersHTTP_MalformedIDsAnswerInvalidID`,
`MapCreditWrite_EveryRefusalIsTyped`, `CorrectionErrors_UnsetFieldIs422`,
`CrmWrites_NULInTextIs422WithAFieldCode`,
`Documents_OutOfScopeIs404AndRendersNothing`, `DecodeStrict_RefusesRetiredAndUnknownFields`.
Nothing is left in `cmd/api` under this heading to move.

**Batch 3 (rate and scope tables): no move.** `CreateUser_TheBudgetIsTheActingPersons`
and `Refresh_TheBudgetIsTheSessionsNotTheAddresss` both live in
`cmd/api/login_limit_e2e_test.go` beside two more of the same family, and all
four are journeys through the composed chain and the production Argon2 gate:
`TestE2E_Login_ProductionLimitsLetWrongPasswordsReachTheLockout` needs the real
lockout and the real limiter to meet in the right order;
`TestE2E_Login_FortyAtOnceFromOneAddress` runs forty sign-ins on the production
Argon2 pool; the budget test is two companies, one over budget and one not.
`internal/common/httpmw` already holds the pure counterpart
(`ratelimit_test.go`, `route_ratelimit_test.go`, `chain_test.go`,
`account_ratelimit_test.go`) and contains no test of either budget name.

**Batch 4 (wiring renames): done, and bounded to three files.** Renamed on
2026-12-22, each a file that held no test function and so was misnamed outright:

| from | to |
|---|---|
| `cmd/api/authority_attacks_world_e2e_test.go` | `cmd/api/authority_attacks_world_helpers_test.go` |
| `cmd/api/home_perf_approvals_e2e_test.go` | `cmd/api/home_perf_approvals_helpers_test.go` |
| `cmd/api/owner_helpers_e2e_test.go` | `cmd/api/owner_helpers_test.go` |

The rename updated `rawSQLInTestsAllowList` (`internal/architecture/test_parity_arch_test.go`)
and the same path in `internal/architecture/KNOWN_VIOLATIONS.md`, both of which
name files by exact path. The remaining fifteen files in the checklist keep their
names, for two reasons recorded here so they are not re-opened:

- The eleven `authority_attacks_*` files are one suite (`TestAttack_*`); no
  per-file name can be honest without splitting the suite, and their content
  does drive the composed server, so `_e2e_test.go` is not a lie about them.
- `http_flow`, `import_conformance`, `security_stamp_invalidation` and
  `task_members_states` hold journeys. The plan's rule — "`*_e2e_test.go` must
  hold a `TestE2E_` function" — is not enforced by any gate, and satisfying it
  would mean renaming test functions. **Test function names are load-bearing
  here**: `cmd/api/cross_tenant_e2e_test.go` keys the fixture generator by
  `t.Name()` (`fixtureFakers.LoadOrStore(t.Name(), faketest.New(t))`), so a
  renamed function gets different generated data and can break its own
  assertions. The rule is retired rather than paid for: `*_e2e_test.go` now means
  what it actually describes — a file whose tests drive the composed server and
  a real Postgres.

---

`cmd/api` file names were half-checked mechanically: the files whose whole
content is wiring or safety do carry those names (12 files now end in
`_wiring_test.go` or `_safety_test.go`), but **18 files
named `*_e2e_test.go` hold no `TestE2E_` func** — the claim that every remaining
one does was wrong when it was written, and is wrong now. They are the checklist
for the naming pass, and Wave 3 renames or re-classifies each:

| file (`cmd/api/`) | test funcs | the family it actually holds |
|---|---|---|
| `authority_attacks_adduser_e2e_test.go` | 4 | `TestAttack_AddUsers_*` |
| `authority_attacks_inputs_e2e_test.go` | 4 | `TestAttack_Inputs_*` |
| `authority_attacks_members_e2e_test.go` | 3 | `TestAttack_Members_*` |
| `authority_attacks_operators_e2e_test.go` | 4 | `TestAttack_Operators_*` |
| `authority_attacks_oracle_e2e_test.go` | 3 | `TestAttack_Oracles_*` |
| `authority_attacks_races_e2e_test.go` | 2 | `TestAttack_Races_*` |
| `authority_attacks_races_requests_e2e_test.go` | 4 | `TestAttack_Persons_*`, `TestAttack_Races_*` |
| `authority_attacks_requests_e2e_test.go` | 2 | `TestAttack_Requests_*` |
| `authority_attacks_roles_e2e_test.go` | 3 | `TestAttack_Roles_*` |
| `authority_attacks_stale_e2e_test.go` | 1 | `TestAttack_Stale_*` |
| `authority_attacks_world_e2e_test.go` | 0 | helpers only (`newAttackWorld`, `atkSpecs`, `atkRoutePerms`) |
| `home_perf_approvals_e2e_test.go` | 0 | helpers only (`seedPerfApprovals`) |
| `http_flow_e2e_test.go` | 2 | `TestHTTPFlow_*` |
| `impersonation_store_pg_e2e_test.go` | 3 | `TestImpersonationStorePG_*`, `TestImpersonationEnd_*` |
| `import_conformance_e2e_test.go` | 7 | `TestImports_*`, `TestImportInbox_*`, `TestWithin_*` |
| `owner_helpers_e2e_test.go` | 0 | helpers only (`ownerCount`, `ownerDo`, `countWrittenEvents`) |
| `security_stamp_invalidation_e2e_test.go` | 1 | `TestSecurityStampInvalidation_*` — **stays named**: a journey, per the table above |
| `task_members_states_e2e_test.go` | 1 | `TestCreateWorkItem_InactiveAssigneeAccepted` — **stays named**: already honest, per the table above |

The eleven `authority_attacks_*` files are one suite (`TestAttack_*`) that no
rename can make honest per-file without splitting it; the three helper-only
files are misnamed outright and should lose the `_e2e_test.go` suffix.

The file-names-are-decided claim is therefore *not* re-asserted here. Re-derive
it with:

```
for f in cmd/api/*_e2e_test.go; do grep -qE '^func TestE2E_' "$f" || echo "$f"; done
```

## The faker's uniqueness rules (fixed 2026-12-21, after the first full `cmd/api` run)

The first full run of `cmd/api` after the fixture was rewired to `faketest` failed 110
tests, in two classes, both from the generator rather than from the code under test:

- a fixture built as a struct literal (seven files) had no generator at all, and the
  guard added with the fixture field failed those tests loudly instead of silently
  filling them from a fresh generator;
- `Label`/`Email` returned the same string every call, so a test that creates several
  members under one prefix (a spawn helper in a loop) hit `409 user_already_member`.

Both are settled in the generator, not at the call sites:

- the generator is **per test**, keyed by `t.Name()` in `cmd/api/cross_tenant_e2e_test.go`
  (`fixtureFakers`), so a hand-built fixture shares the token of the test it belongs to
  and `gen.Label(...)` stays searchable for the whole test;
- `Label` counts its calls: `label-token-n`. The token keeps a second run clear of the
  previous run's rows on the persistent database, the counter keeps a second call in the
  same test clear of the first, and the label stays a prefix, so a test still finds every
  row it created with a search for the label it passed in.

## Running the reclassified suite locally (2026-12-22)

`cmd/api` is 826 tests and ~28 minutes in one binary — past the 15-minute per-package
timeout every other package keeps, and past the 20-minute ceiling a local run works to.
CI already deals it across `scripts/testshard` slices, one per runner. Locally the same
deal now runs in parallel waves:

- `scripts/testlist` holds the listing (`go test -list`), the round-robin deal and the
  anchored `-run` pattern; `scripts/testshard` (CI, unchanged CLI) and the new
  `scripts/testslices` (local) are thin mains over it.
- `task test:int:cmdapi` runs `go run ./scripts/testslices -of=N -p=N -timeout=15m ./cmd/api/...`
  (`SLICES=N`, default 6). One line per slice, the failing slices' output dumped once, and
  a non-zero exit when any slice fails or comes back empty.
- `test:int` itself is now `./...` minus `cmd/api` (all packages in parallel — the shared
  permanent server is built for concurrent binaries), then that task.

Why a Go runner and not shell — two traps in the shell Task drops into, both
re-measured 2026-12-22 by running them inside a task:

- `xargs` there is Go coreutils, which has no `-P`, so "run N slices at once"
  has no shell spelling: `echo a | xargs -P 2 -n 1 echo` fails the whole task
  with *coreutils: flag provided but not defined: -P*.
- a bare `wait` returns 0 after a background job that exited non-zero: with
  `sh -c 'exit 9' & wait`, `$?` prints 0. (`wait $!` does propagate the 9, so
  the trap is avoidable — but it is the default spelling that is wrong, and a
  slice loop written the obvious way reports green over a failed slice.)

`scripts/testslices` collects each slice's error directly rather than through a
shell, and `scripts/testlist.Deal` returns an error for an empty slice, so a
broken listing can never turn into an empty `-run` (which in Go means *every*
test).
