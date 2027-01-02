# ADR 0076 — Organisation hierarchy, record visibility and the people lifecycle (join, move, leave)

**Status:** Accepted (owner delegated the decision to Fable, 2026-11-26; the three open questions of section 9 take their stated defaults). Written against `fix/commerce-integrity` at 7b098be.
**Date:** 2026-11-26
**Amends:** [ADR 0075](0075-lead-scope-own-team-all.md) (the team walk, writes, reminders, the seeded grants) and two rules of [ADR 0069](0069-rank-hierarchy-and-grant-authority.md) (D3: replacing a manager who is inactive; D8: who "the requester's manager" is). ADR 0071, 0073 and 0074 stand as written. The amendments are also written into those two ADRs.
**Closes review findings** (`.superpowers/sdd/final-review-go.md`): N-1, N-2, N-3, N-5, N-6, N-9, and N-4 through the test matrix. N-8 gets a measured trigger, not a build.
**Delivered in phases.** Phase A (branch `feat/g4a-hierarchy-foundation`) builds the foundation; Phase B builds the CRM, Tasks, Orders and Dispatch behaviour on it; G4d (branch `feat/g4d-identity-lifecycle`) builds the identity items Phase A deferred (L12, names, directory filters, audit-feed filters). The section "Implementation status" at the end says exactly what each phase holds.

## Phase A resolver API (what the Phase B modules consume)

This is the stable surface. A module calls it once per request, reuses the answer for every check in that request, and never reads the reporting tree or the permission names itself.

```go
// internal/common/hierarchy — the one description of the tree
const MaxReportingDepth = 64
type Node struct { ID string; Active bool; Depth int }          // Depth 0 = the member asked about
type Reader interface {
    Subtree(ctx, tenantID tenancy.ID, memberID string) ([]Node, error)          // member first, any status, cycle/depth-guarded
    EffectiveManager(ctx, tenantID tenancy.ID, memberID string) (string, error) // nearest ACTIVE above; else the active Company Owner; "" if none
}
func IDs(nodes []Node) []string; func ActiveIDs(nodes []Node) []string

// internal/common/leadscope — which records a caller sees
type Perms struct{ ReadAll, ReadTeam, ReadUnassigned string }   // a module's own permission names; "" = no such tier
func Resolve(ctx, team TeamReader, tenantID tenancy.ID, in Input) (Scope, error)
// internal/identity/ports/authn — the ONE place permissions become a scope
func ResolveLeadScope(ctx, team leadscope.TeamReader, perms leadscope.Perms) (leadscope.Scope, error)

// Scope (zero value sees nothing)
Unrestricted() bool                 // the whole company
Members() []string                  // assignees whose records are visible (inactive included); nil when unrestricted
Allows(assignee string) bool        // "" = an unassigned lead: true only when SeesUnassigned()
SeesUnassigned() bool               // all, or crm.leads.read_unassigned (V5)
MayAssignTo(member string) bool     // W5: restricted scope = ACTIVE member of the caller's team; unrestricted = true, the caller confirms the member is active in the company
LeadFilter(ctx, src, tenantID) (leadIDs []string, restricted bool, err error)
CanSeeLead(ctx, src, tenantID, leadID) (bool, error)
```

* `leadscope.TeamReader` is the one method `Subtree`; `hierarchy.Reader` satisfies it, and `cmd/api` binds the same `*hierarchypg.Reader` (`internal/common/hierarchy/hierarchypg`, shared with `cmd/worker`) to every module (CRM and Orders `LeadTeam`; Tasks through `tasksHierarchyAdapter`, which keeps its own `ListSubordinateMembershipIDs` interface and returns the active members of the walk).
* The see-everything set is all-scope inside `authn.ResolveLeadScope` with no module naming it: `CanActAcrossTenants` (Super Admin; platform users holding `platform.tenants.view`) or the module's `ReadAll` satisfied (which `tenant.admin` implies: Company Owner and the Administrator tier). Functional all (dispatch, accounts) is a role that holds the module's `read_all`.
* A scope that cannot be resolved is an error the handler turns into 500 plus an ERROR log. Never an empty scope.
* `hierarchy.Reader.Subtree` logs ERROR and raises `leadkart.hierarchy.walk_truncated` when it meets a cycle or the depth cap, and returns what it found.
* `authority.Member.EffectiveManager()` / `WithEffectiveManager` carry the effective manager inside the identity module's policy (W10).
* Tests that pin the contract: `internal/common/leadscope/leadscope_test.go`, `internal/identity/ports/authn/authorize_test.go` (`TestResolveLeadScope*`), `cmd/api/hierarchy_reader_integration_test.go`.

## The decision in short

1. The **reporting tree** (one manager per member) decides whose records a manager sees. A manager at any depth sees their whole subtree. Rank decides authority over people, never visibility. Territory and dotted lines are not used.
2. Three scopes, chosen by permissions: **own**, **team** (subtree), **all**. Back-office functions get **all** on their own function's records only. Company Owner, the Administrator tier, Super Admin and platform users see everything.
3. **Sales Manager and Senior Manager follow the tree** (team), not see-all. A manager at the top of the sales tree sees all sales because everyone reports up to them.
4. **A write follows the read scope.** A record outside the caller's scope answers 404 on every route, read or write, exactly as a record that does not exist.
5. **A leaver** is deactivated at once, never blocked by the records they hold. Nothing is rewritten: their records stay theirs, stay visible to their manager chain, and wait in a handover queue until the team lead reassigns them. Everything they did stays attributed to them and visible on the record for good.
6. **A leaver who managed people:** their reports stay linked; the managers above still see everyone; the nearest active manager above stands in until someone moves the reports (prompted, one call, never automatic).
7. Platform staff access to a company is logged durably, request by request, with a reason.

---

## 1. Context

### What exists today

- Every member (a membership of one person in one company) may have one manager: `identity.tenant_memberships.reports_to`, same company by foreign key, maintained by `PUT /users/{id}/manager`. Cycles are refused in the command (`rejectManagerCycle`, bounded at 64) and the database refuses only a self-link.
- ADR 0075 gave lead-linked records three scopes (own, team, all) resolved by `internal/common/leadscope` and `authn.ResolveLeadScope` from permissions. The team walk is the recursive query in `cmd/api/tasks_hierarchy_bridge.go`.
- CRM narrows its writes by scope. Orders does not (N-1). Tasks narrows only its list; its detail read and its writes are not narrowed. Consignment notes are not narrowed at all (N-9).
- The walk skips inactive members and does not pass through them (N-3), has no cycle or depth guard (N-2), and Sales Manager and Senior Manager are seeded with see-all (N-6).
- Deactivating a member sets `status = 'inactive'` and `left_at`, ends their sessions, and leaves `reports_to` and every record they hold untouched. There is no handover flow.
- A lead in a terminal stage (converted, lost) cannot be reassigned, so a leaver's customers can never get a new owner.

### The owner's rulings (binding)

- "What does a real organisation hierarchy look like is what we would implement here as well. Just one change is that Company Admin, Platform Users, Company Owner and SuperAdmin can see everything as well."
- "Own lead, team lead can see his team's orders, dispatch team, admin and owner can see all. So keep it permissions and roles based. Role and permission combination decides what is visible to whom."
- On a leaver: "Leads get reassigned by the team lead. But anything that person has done till date should be audited and visible even after they have left the org. Follow what organisations do."
- Standing rules: data is never deleted (active or inactive only); roles are created only by LeadKart, companies only assign them; business rules are company settings where there is a real choice; pre-launch, so no compatibility shims and no backfills.

### How established systems answer the same questions

| Question | What established systems do | What LeadKart takes |
|---|---|---|
| What defines "my team"? | Workday: the supervisory organisation; every worker has one manager and a manager's access is inherited down the tree. Dynamics 365: the manager hierarchy. Salesforce: a role tree built to mirror the reporting tree. Google and Meta: access groups derived from the management chain. | The reporting tree (H1). |
| Who sees a record by default? | Salesforce "Private" default: the owner, everyone above the owner, and holders of "View All". Least privilege everywhere. | own / team / all (V1). |
| How does back office see its whole function? | Salesforce "View All" per object; Dynamics "Organization" access level per table. | `read_all` on that function's records only (V2). |
| Records that hang off another record | Salesforce "Controlled by Parent". | Everything on a lead follows the lead (V6). |
| A user leaves | Access ends at once. Their records stay owned by the inactive user and stay visible up the hierarchy until someone transfers them (Salesforce mass transfer; HubSpot and Zoho prompt for a new owner and the prompt can be skipped). "Created by" and history never change. | L1 to L7. |
| A manager leaves | Workday: the position is vacant, the manager above inherits until it is filled, and HR moves the workers. | Effective manager (H5), prompted transfer (L8). |
| Vendor staff reading customer data | Google Access Transparency, Microsoft Customer Lockbox: a recorded reason, a durable log of each access, and review. | P1 to P5. |
| A record you may not see | "Not found", never "forbidden". | V10, W1. |

Why the reporting tree and not a Salesforce-style role tree: a role tree needs one role per team ("Sales Rep North", "Sales Manager North"). LeadKart's roles are created by LeadKart only, so a company cannot make per-team roles. The per-person manager link already exists, companies already maintain it, and it says exactly which team lead a rep belongs to.

### Terms

- **Member:** one person's membership in one company. Every id in this document is a membership id unless it says "person".
- **Subtree of M:** M and everyone under M in the reporting tree, at any depth, active or not.
- **Effective manager of M:** the nearest *active* member above M in the tree.
- **Owner of a record:** the member whose scope the record belongs to (for anything on a lead: the lead's current assignee).
- **Attribution:** the actor stamps on a record (`created_by`, `assigned_by`, `logged_by`, and so on). Attribution never changes; ownership can.

---

## 2. Decision

Rule ids (H, V, W, L, P, A, F) are stable so code comments and tests can cite them.

### 2.1 Hierarchy model

**H1. One tree per company: the reporting tree.** Each member has at most one manager in the same company (`reports_to`). This tree, and nothing else, defines "team" for visibility.

**H2. Rank is not visibility.** A role's hierarchy level (ADR 0069) decides who may act on whom and constrains the tree (a manager must strictly outrank the report). It never widens what records a member sees. Role-parent edges (ADR 0058) stay metadata.

**H3. A manager sees the whole subtree.** Team scope is the member plus every member under them, at any depth. There is no per-level setting and no difference between direct and indirect reports.

**H4. The walk includes inactive members and passes through them** (fixes N-3). Deactivation never clears `reports_to`, so:
- records still assigned to a leaver stay visible to the leaver's manager chain;
- the reports of an inactive manager stay visible to the managers above.

There is one tree query for every module. It returns `(id, active, depth)` for the member and everyone under them, any status. A caller that needs active members only (an assignment target) filters on `active`. The Tasks "target must be an active subordinate" rule keeps working through that filter.

**H5. Effective manager.** Wherever a living person is needed (who is accountable for a leaver's records, who receives their due reminders, who approves a request when the direct manager has left), the answer is the nearest active member above in the tree. It is computed when asked and never written to a row (amended in the G4 fix wave: the one exception is a derived projection, `crm.reminders.responsible_membership_id`, see L4 and the fix-wave section; it caches this answer on a pending reminder so "my reminders" is one indexed read, is refreshed by the mature-lead scan and the hourly custody sweep, carries no domain event and is never attribution). If there is none, the answer is the Company Owner.

**H6. No matrix, no dotted line.** One manager per member. Access across teams is given by a role or a permission override (V2, V3), never by a second manager.

**H7. Territory does not drive visibility.** State, district and pincode on a lead may later drive who a new lead is routed to. Who sees a lead stays: its assignee, the assignee's chain, and holders of all.

**H8. Cycles and depth are refused at write time.** `PUT /users/{id}/manager` and the bulk transfer (L8) run under the tenant authority lock and answer 422 `manager_not_eligible` when:
- the proposed manager is the member or anyone under the member (a cycle);
- the tree would be deeper than `MaxReportingDepth` (64, one shared constant): depth of the manager from its root, plus one, plus the height of the subtree under the member. Today only the chain above the manager is bounded, so a deep subtree can be attached under a deep chain.

A database trigger on `reports_to` is the second line of defence for writes that bypass the command (a seed, an import, repair SQL): it walks at most `MaxReportingDepth` ancestors of the new manager and raises if it meets the row's own id or runs out of depth.

**H9. The read is guarded too** (fixes N-2). The tree query uses the `CYCLE` clause (PostgreSQL 14+; production runs 17) and carries a depth column capped at `MaxReportingDepth`:

```sql
WITH RECURSIVE tree AS (
    SELECT id, status, 0 AS depth
    FROM   identity.tenant_memberships
    WHERE  tenant_id = $1 AND id = $2
  UNION ALL
    SELECT m.id, m.status, t.depth + 1
    FROM   identity.tenant_memberships m
    JOIN   tree t ON m.reports_to = t.id
    WHERE  m.tenant_id = $1 AND t.depth < $3
) CYCLE id SET is_cycle USING path
SELECT id, status, depth FROM tree WHERE NOT is_cycle;
```

If the guard fires (a cycle row, or a row at the cap that still has reports), the query returns what it found, logs at ERROR and raises the counter `leadkart.hierarchy.walk_truncated`. It never loops and never widens a scope.

**H10. One person in several companies.** The tree, every scope and every ownership are keyed by membership id, never by person id. A person who works in a second company has a separate membership there, with its own manager, team and records; nothing crosses companies. The existing rule "one active membership per person at a time" (`uq_memberships_person_active`, 409 `person_active_elsewhere`) is unchanged, and nothing here depends on it. LeadKart staff are members of the platform company only; they reach a company through the operator scope or an impersonation session (2.6), never through a membership in it.

**H11. A member with no manager is a root.** Nobody sees a root's records through team scope; holders of all do. Owners and the Administrator tier are legitimate roots. Below that tier a missing manager is flagged, not refused (2.8).

### 2.2 Visibility scopes

**V1. Three scopes per record family, chosen by permissions, never by a role's name** (ADR 0075 stands):

| Scope | Granted by | Sees |
|---|---|---|
| own | the family's `read` alone | records the caller owns |
| team | `read` + `read_team` | own, plus those owned by anyone in the caller's subtree |
| all | `read` + `read_all`, or `tenant.admin`, or platform reach | every record of the company |

A scope permission widens what `read` shows. None of them grants read by itself.

**V2. "Functional all" is the all scope on that function's own records, nothing more.** Dispatch holds all on orders (and so on consignment notes). Accounts holds all on orders, payments, invoices and credit notes. Purchase works on inventory, which has no personal owner. A functional role holds no permission on another function's records: dispatch and accounts hold nothing in CRM and nothing on quotations.

**V3. Company-wide.** `tenant.admin` implies every scope permission, so Company Owner, Administrator and Office Administrator see everything. A Super Admin, and a platform user who holds `platform.tenants.view`, are all-scope in any company (2.6). This is the owner's one change to the real-organisation model.

**V4. Sales Manager and Senior Manager follow the tree** (decides N-6): they hold `read_team`, not `read_all`. A regional manager sees their region; the head of sales sees all sales because the whole sales tree reports up to them. Two managers who each run a region do not see each other's customers. When one named person must see everything regardless of the tree, an Owner or Administrator grants that member the `read_all` permissions by override, or assigns them the Administrator role. No role below the Administrator tier is seeded with company-wide sight of leads, quotations or tasks.

**V5. The unassigned pool.** A lead with no assignee is visible to holders of all and to holders of the new permission `crm.leads.read_unassigned`, who may assign it (within W5). Sales Manager and Senior Manager are seeded with it, so the people who distribute incoming leads can still see them after V4. It widens `crm.leads.read` only. Orders and quotations never sit on an unassigned lead, because a lead cannot be unassigned once assigned.

**V6. Everything on a lead follows the lead.** The owner of a lead is its current assignee. Quotations, orders, payments, invoices, credit notes, consignment notes, call logs, the assignment history and reminders have no owner of their own: each is visible exactly when its lead is. Reassigning the lead moves all of it in one step.

**V7. Attribution is separate and permanent.** `created_by`, `assigned_by`, `logged_by`, `approved_by`, `rejected_by`, `recorded_by`, `issued_by`, `converted_by` and `lost_by` are written once and never changed by a reassignment, a move or a deactivation. A record always shows who did what.

**V8. Totals follow scope.** Counts, sums, dashboards, Home widgets, search results, exports and notification text are computed over the caller's scope. A scoped caller never receives a company total.

**V9. No sideways or upward sight.** Two reps under the same team lead do not see each other's records. A rep does not see their manager's records.

**V10. Outside the scope means it does not exist.** A single read answers 404 with the same code as an unknown id. A list leaves the record out without a trace.

**V11. Names are company-internal.** Any signed-in member can resolve the display name and active flag of a colleague's membership id, including an inactive one, so "created by" always shows a name. Email, phone, roles and the reporting line still need `identity.users.view`.

### 2.3 Which scope each record follows

| Record | Owner | Read gate and scope permissions | Notes |
|---|---|---|---|
| Lead | `crm_leads.assignee_membership_id` | `crm.leads.read` + `read_team` / `read_all` (+ `read_unassigned`) | as built |
| Call log | its lead | the lead's | `logged_by` is attribution only |
| Assignment history | its lead | the lead's | |
| Reminder | its lead | the lead's | **changes:** today it follows the reminder's own assignee, which leaves old reminders readable by the old chain after a transfer. `assigned_to` stays as "who is reminded". |
| Quotation | its lead | `orders.quotations.read` + `read_team` / `read_all` | as built |
| Order | its lead | `orders.orders.read` + `read_team` / `read_all` | as built |
| Payment, invoice, credit note | its order, so its lead | the route's own permission + the order's scope | as built for reads |
| Consignment note | its order, so its lead | `dispatch.consignment_notes.read` + the caller's **orders** scope (`orders.orders.read_team` / `read_all`) | **changes** (decides N-9): no second set of scope permissions |
| Task (work item) | the member it is assigned to; the member who assigned it also owns it | `tasks.work_items.read` + new `read_team` / existing `read_all` | **changes:** adds the team tier; the detail read and the writes become scoped |
| Notification | its recipient | own only, always | as built |
| Products, batches, stock | the company | the inventory permissions | no personal owner |
| Members, roles, company settings | the company | their own permissions; rank rules of ADR 0069 for writes | |
| Permission request | requester and those who may decide it | ADR 0069 D8 | |
| Audit trail | the company | 2.7 | |

Tasks are owned by assignee and not by lead because a task is a general work request that can point at any record or none. A task created for a member outside the creator's team stays visible to its creator ("assigned by me").

### 2.4 Writes

**W1. A write follows the read scope** (fixes N-1). Before any command runs on an existing record, the handler resolves the caller's scope for that record. Outside the scope: 404 with the record's own not-found code, identical to an unknown id, and the command does not run. This applies to:
- Orders: revise, approve and reject a quotation; token payment, confirm, pack, invoice, cancel, complete, record payment and credit note on an order (the credit-note lookup uses the caller's scope, not `leadscope.All()`);
- CRM: every lead and reminder write (already built through `OnlyAssignedTo`);
- Tasks: start, complete, cancel and reassign;
- Dispatch: every consignment-note transition.

**W2. One order of checks on every route:** 401 (no valid session), 403 (the caller lacks the route's permission), 400 (malformed id or body), 404 (unknown or outside scope), then 409 (state) and 422 (input). State and validation answers are only ever given for a record inside the scope, so they reveal nothing.

**W3. Creating under a parent needs the parent in scope.** A quotation needs its lead in the caller's quotation scope (else 404 `lead_not_found`, the same for an unknown lead). A consignment note, a payment and a credit note need the order in scope. Calls and reminders need the lead in scope (built).

**W4. Managers act downward.** A caller with team scope and the action's permission may act on any record in their subtree, at any depth. The actor stamp records the manager, not the owner.

**W5. Assignment targets.** The new assignee of a lead must be an active member of the company and inside the actor's scope: the actor or their subtree for a team-scope actor, anyone active for an all-scope actor. Tasks have their own target rule (owner decision 2027-01-02, following Bitrix24; it replaces "creating needs only an active assignee"), one rule for creating a task, creating or changing a recurring series, and reassigning one or many: the actor, anyone under the actor, and the colleagues who report to the same manager. The reporting tree is the "department" here; the free-text department field is not read, and a member with no manager has no colleagues. Seniors and other teams need `tasks.work_items.assign_outside_team` ("Give tasks outside your team"), which no ordinary role carries and which is granted per person; all-scope actors reach anyone. Anything else (unknown, left, outside the rule) is one answer: 422 `assignee_not_eligible`. A task the system raises itself, and a leaver's handover (ADR 0077), are not limited by it. `GET /users/search` (the assignment picker) returns only eligible targets.

**W6. Ownership can be transferred in every lead stage.** A converted lead is a customer and a lost lead is still someone's record; both must be able to change hands. Stage and temperature changes on a terminal lead stay refused (409).

**W7. What moves with a lead.** In the same transaction as the assignment: one `crm.assignment_history` row, and every pending reminder on that lead assigned to the previous assignee is re-pointed to the new one. By event (`crm.lead_assigned.v1`): open tasks whose source is that lead and whose assignee is the previous assignee are reassigned to the new one.

**W8. Where the check runs.** Inside the command's transaction when the module owns the data (CRM, Tasks). Before the command, through the composition-root bridge, when it does not (Orders, Dispatch). The short gap between check and write after a concurrent reassignment is accepted, as the review recommends.

**W9. Platform staff.** Under the operator scope every module outside identity administration stays read-only (403 `tenant_scope_read_only`, unchanged). An impersonation session writes with Administrator-equivalent authority and every row carries the operator (ADR 0069).

**W10. Approvals go up the chain.** Wherever an approval step exists, the approver is the requester's effective manager (H5) holding the approving permission and strictly outranking the requester; the Administrator tier is the fallback; nobody approves their own request. For permission requests this is ADR 0069 D8 with "the requester's manager" read as the effective manager. This document adds no new approval flow.

**W11. The answer of a write** stays ADR 0074. Because an out-of-scope write is now 404 before it runs, the "204 because the result is outside your scope" answer remains only for a caller without the read permission, and for the race in W8.

### 2.5 Leaver and mover lifecycle

**L1. Deactivation is immediate and is never blocked by what the member holds.** Ending access is a security action; handover is business cleanup and comes after. The only refusals are the existing ones (rank, last owner).

**L2. Deactivation rewrites nothing.** The member's leads, tasks and reminders keep their assignee. The member keeps `reports_to`. Their direct reports keep `reports_to`.

**L3. History stays attributed and visible.** Every actor stamp and history row keeps the leaver's membership id. Their name resolves for good (V11). Whoever can see a record sees everything the leaver did on it.

**L4. Who is responsible meanwhile.** Until a record is reassigned, its accountable owner is the leaver's effective manager (H5). That member receives the leaver's due reminders and task notifications and sees the records in a handover queue. The record's assignee is not changed, so the trail still reads "X's lead, reassigned by Y to Z on this date", never "auto-moved to the manager".

**L5. Who reassigns.** Any holder of `crm.leads.assign` whose scope contains the lead: in practice the leaver's team lead (now seeded with the permission), any manager above, or an Administrator or Owner. The target follows W5.

**L6. Bulk reassignment.** One call transfers either a list of leads or "everything of member A", optionally narrowed by stage, to member B, with a reason. Each lead gets its own history row; the rows of one call share a `batch_id`. Tasks have the same call for open work items.

**L7. After reassignment the records belong to the new assignee's chain.** If that chain is a different one, the old chain no longer sees them. The assignment history shows the transfer to everyone who can see the lead.

**L8. A leaver who managed people.** Nothing changes for the reports at the moment of deactivation: the managers above still see them (H4) and their approvals go to the effective manager (W10). The member doing the deactivation is prompted to move the direct reports, with the leaver's own effective manager as the default choice; one call does it (`POST /users/{id}/reports/transfer`). It is never automatic, because an automatic re-parent is a rewrite nobody chose and cannot be undone on a rehire. Until it is done, the members list flags "reports to an inactive manager".
*Amends ADR 0069 D3:* when the current manager is inactive, replacing them needs no authority over them; the actor still needs authority over the report and an eligible new manager. A departed manager has no claim on the link.

**L9. Rehire (reactivation).** The membership becomes active with the same manager link, the same roles and whatever is still assigned to it. Records reassigned in the meantime are not returned.

**L10. A mover (new manager).** The mover's records move with them: ownership is unchanged, so from the next request the new chain sees them and the old chain does not. When the customers should stay with the old team, the leads are handed over before the move with the same bulk call; the move screen offers this first. History is untouched.

**L11. A role change.** Scope follows the member's permissions from their next token (the security stamp rotates, as today). When a member loses the CRM permissions while still holding leads, the screen that removes the role offers the same handover.

**L12. Reporting-line history.** Every manager change (set, cleared, bulk transfer) appends one row to a new `identity.reporting_line_history` table in the same transaction: member, previous manager, new manager, who changed it, reason, time. It is the people-side twin of `crm.assignment_history`.

### 2.6 Platform staff in a company

**P1. Who.** A Super Admin, and a platform member who holds `platform.tenants.view` (`authn.CanActAcrossTenants`, unchanged), are all-scope in every company. A platform role without that permission (a lead-verification agent) does not enter companies.

**P2. Two doors, unchanged.** The operator scope (`X-Tenant-Id`, set only by the web's server): read-only outside identity administration. An impersonation session: a reason, a time limit, Administrator-equivalent writes, the refusal list of ADR 0069.

**P3. A reason for every entry.** Entering a company through the operator scope needs a reason, given once per entry (a short pick-list plus optional text). The web's server keeps it with the scope cookie and sends it as `X-Tenant-Scope-Reason`; a foreign-scope request without it is 400 `tenant_scope_reason_required`. Impersonation already requires a reason.

**P4. A durable trail of reads.** Every request a platform user runs in a foreign company writes one audit row. A read writes action `platform.scope.read` with the operator's person id, the company, the method, the route pattern, the ids in the path, the status and the reason. Writes already carry the operator on their audit and outbox rows. The row is written the way audit rows are today (a failed audit write is logged and counted, and does not fail the request); the counter is alerted on.

*Amended by [ADR 0087](0087-every-write-is-audited-at-the-edge.md) (2026-12-13): a foreign-company write leaves ONE row, the edge write audit's, written as `platform.scope.write` with the company entered, the operator and the reason; `authn.TenantScope` records reads only. Every other write leaves one `api.write` row.*

**P5. Who reads the trail.** A Super Admin, through a platform route gated by a new platform-reserved permission `platform.audit.view`. The rows are left out of the company's own audit feed until open question 1 is answered.

### 2.7 Audit trail

**A1. What is recorded,** all of it append-only and kept without an age limit (ADR 0071):
- every command: who (person and membership), which company, what, when, outcome, and the platform operator when there is one (as built);
- every write request at the API edge, success or refusal, anonymous included: one row with the route, the answer and the Super Admin and platform flags; a verified caller's write refused before routing too, an anonymous one only counted ([ADR 0087](0087-every-write-is-audited-at-the-edge.md));
- people: member created, role assigned and revoked, permission overrides changed, manager set and cleared and transferred (L12), deactivated and reactivated with the reason;
- ownership: every lead assignment (previous, new, by whom, reason, batch) and every task reassignment;
- platform access (P4) and impersonation sessions: their start and end as outbox events (`identity.impersonation_started.v1`, `identity.impersonation_ended.v1`: operator, session, company, reason, the operator's super flag) and edge rows naming the session and company (ADR 0087);
- the actor stamps on each record (V7).

**A2. A record's history is read with the record.** Whoever can read a lead can read its assignment history and its call logs; whoever can read an order can read its payments, invoice and credit notes. Two reads are missing today and are added: the calls and the assignments of a lead. The G4 fix wave adds two more, so that every reassignment is readable: the reassignment history of a task (`GET /tasks/work-items/{id}/assignments`) and the moves of a lead's reminders (`GET /crm/leads/{id}/reminder-assignments`), each following the scope of its record.

**A3. A person's trail.** "Everything X did in this company" is the company audit feed filtered by actor. It works for an inactive member. Readers: Company Owner and the Administrator tier (`identity.tenants.view_audit`, the feed's own permission, so viewing a company does not grant its trail; `tenant.admin` implies it), a Super Admin and platform users. A member reads their own trail (`/auth/me/activity`) while active.

**A4. Managers do not read the system audit log.** They see what their team did through the records themselves (A2). The raw log is for administrators, by least privilege.

### 2.8 Edge cases and API answers

| Case | Behaviour |
|---|---|
| No valid session; caller deactivated mid-session | 401 (`unauthenticated`, `stale_token`), unchanged; a deactivated caller is out within the stamp window (30 s) |
| Caller lacks the route's permission | 403 `forbidden` |
| Read or write on a record outside the scope | 404, the record's own not-found code, identical to an unknown id; nothing runs |
| Record in scope, wrong state / bad input | 409 / 422 |
| Create under a parent outside the scope | 404 `lead_not_found` / `order_not_found` |
| List filtered by a record outside the scope (`customer_lead_id`, `order_id`) | the same answer as for a record that does not exist (an empty page) |
| List or bulk call naming a member outside the scope (`?assignee=`, `from_assignee_membership_id`) | 403 `forbidden`, the same for a real and an unknown member |
| Assignment target unknown, inactive or outside the W5 rule | 422 `assignee_not_eligible` (replaces Tasks' 403 `reassign_forbidden` and 422 `assignee_inactive`) |
| Manager unknown, inactive, not more senior, a cycle, too deep | 422 `manager_not_eligible` (unchanged code) |
| Actor may not act on the member | 403 `insufficient_rank` / `self_modification_forbidden` (unchanged) |
| The scope cannot be resolved (database error) | 500 `internal_error`, logged at ERROR, in every module (fixes N-5: CRM no longer answers an empty list) |
| No manager set | Not an error. The member is a root: visible to themself and to holders of all. The members list can filter them (`?manager=none`) and Home warns the Administrator tier. The add-member screen asks for "Reports to" for anyone below that tier; the API does not refuse an empty one, because roots are legitimate. |
| Team scope with zero reports | Not an error. The subtree is the member alone, so team equals own. |
| The caller has no usable membership id | The zero scope: empty lists, 404 on every record (as built). |
| Lead with no assignee | Visible to all and to `crm.leads.read_unassigned`; 404 to everyone else. |
| The hierarchy changes mid-session | The scope is resolved from the database on each request and is not carried in the token, so a manager change takes effect on the next request. A list being paged simply continues under the new scope. |
| A permission changes mid-session | The security stamp rotates and the old token ends (as built, 30 s at most). |
| A cycle or an over-deep tree is found at read time | The request succeeds with what was found before the guard; ERROR log and counter (H9). |
| Operator scope without a reason | 400 `tenant_scope_reason_required` |
| Bulk transfer | 200 with per-item results; an id outside the scope is skipped as `lead_not_found` |

### 2.9 Performance (India SME scale: up to 5,000 members per company)

**F1. Resolve once per request, no cross-request cache.** The scope is resolved at most once per request and reused by every check in that request. Nothing is cached between requests, so there is nothing to invalidate and no stale window.

**F2. Recursive query, not a closure table.** The walk reads at most the company's members through `idx_memberships_reports_to`. Budget: 5 ms at the 95th percentile for the whole tree of a 5,000-member company, pinned by an integration benchmark. A closure table is revisited only if a company passes 20,000 members or the budget is missed.

**F3. The lead-id list stays for now** (N-8). Orders and quotations are still filtered by the lead ids visible to the scope (ADR 0075). Two numbers are recorded per scoped list: members in scope and lead ids bound. When a scoped list binds more than 50,000 lead ids, or its 95th percentile passes 150 ms, the fix is to store the owner on orders and quotations (`owner_membership_id`, fed by `crm.lead_assigned.v1`) and filter on that column; single reads and writes keep the direct lead check so they never lag. **Status (G4 final fix wave): the owner column is not built; the measurement is, as metrics.** Every scoped Orders or quotation list records two OpenTelemetry histograms, `leadkart.orders.scoped_list.lead_ids_bound` and `leadkart.orders.scoped_list.duration` (attribute `list`), and a Debug line `scoped list` carries the member count as well. The first version logged an INFO line per page of every rep; that cost more than the thing measured, so it is gone. The build waits for the lead-id histogram to pass 50,000 or the duration's 95th percentile to pass 150 ms.

**F4. If a cache is ever added,** it is keyed by company and member, lives at most 30 seconds (the security-stamp profile of ADR 0042), is evicted on manager-changed, deactivated and reactivated events, and never stores "all".

---

## 3. Default role grants

LeadKart seeds these roles for every new company (`internal/identity/app/seed/role_catalog.go`). Rank: lower is more senior.

### 3.1 Scope per module

| Role (rank) | Leads | Quotations | Orders, payments, invoices, credit notes | Consignment notes | Tasks | Inventory | People |
|---|---|---|---|---|---|---|---|
| Company Owner (0) | all | all | all | all | all | all | all |
| Administrator (10) | all | all | all | all | all | all | all |
| Office Administrator (10) | all | all | all | all | all | all | all |
| Senior Manager (15) | **team** + unassigned pool; work, assign | **team**; read | **team**; read | read, **team** (follows orders) | **team**; reassign | read | directory, approve |
| Sales Manager (20) | **team** + unassigned pool; work, assign | **team**; work | **team**; work, record payments | none | **team**; reassign | read | directory, approve |
| Accounts Manager (20) **new** | none | none | all; work (invoice, credit note), record payments | none | team; reassign | none | directory, approve |
| Purchase Manager (20) | none | none | none | none | **team**; reassign | all; work | directory, approve |
| Dispatch Manager (20) | none | none | all; read | all; work | **team**; reassign | stock read | directory, approve |
| HR Manager (20) | none | none | none | none | **team**; reassign | none | directory, approve, reporting lines |
| Team Lead (30) | team; work, **assign** | team; **work** | team; read, **record payments, read invoices** | none | **team**; reassign | none | directory, approve |
| Sales Executive (50) | own; work | own; work | own; read, record payments | none | own | none | none |
| Accounts Executive (50) **new** | none | none | all; read, record payments | none | own | none | none |
| Dispatch Executive (50) | none | none | all; read | all; work | own | none | none |
| Purchase Executive (50) | none | none | none | none | own | **read** | none |
| Office Executive (50) | none | none | none | none | own | none | none |
| HR Executive (50) | none | none | none | none | own | none | **directory** |
| Super Admin (platform) | all, every company | all | all | all | all | all | all |
| Platform user with `platform.tenants.view` | all, every company (read through the operator scope; writes only through impersonation) | all | all | all | all | all | all |
| Platform user without it | none | none | none | none | none | none | none |

Bold marks a change from today's catalogue. "work" is the family's manage permission. "own" for tasks means assigned to me or assigned by me. A sales rep sees the dispatch status of their own orders on the order itself (the order carries the consignment note id and the dispatched and delivered times), so sales roles need no consignment-note permission.

### 3.2 Exact permission keys

New keys: `crm.leads.read_unassigned`, `tasks.work_items.read_team`, `platform.audit.view` (platform-reserved). Every role also keeps `notifications.inbox.read` and `.manage`; every role except Company Owner keeps `identity.meta.request_permission_elevation`.

Bundles:

| Bundle | Keys |
|---|---|
| `tasksMember` | `tasks.work_items.read`, `tasks.work_items.manage` |
| `tasksTeam` (replaces `tasksManager`) | `tasks.work_items.read`, `tasks.work_items.read_team`, `tasks.work_items.manage`, `tasks.work_items.reassign` |
| `directory` | `identity.users.view`, `identity.roles.view` |
| `approver` | `identity.roles.approve` |
| `crmExec` | `crm.leads.read`, `crm.leads.manage` |
| `crmLead` | `crmExec` + `crm.leads.read_team`, `crm.leads.assign` |
| `crmManager` | `crmLead` + `crm.leads.read_unassigned` (no `crm.leads.read_all`) |
| `ordersExec` | `orders.quotations.read`, `orders.quotations.manage`, `orders.orders.read`, `orders.payments.read`, `orders.payments.record`, `orders.invoices.read` |
| `ordersFull` | `ordersExec` + `orders.orders.manage` |
| `ordersRead` | `orders.quotations.read`, `orders.orders.read`, `orders.payments.read`, `orders.invoices.read` |
| `ordersTeamScope` | `orders.quotations.read_team`, `orders.orders.read_team` |
| `accountsRead` | `orders.orders.read`, `orders.orders.read_all`, `orders.payments.read`, `orders.payments.record`, `orders.invoices.read` |
| `invRead` | `inventory.catalog.read`, `inventory.stock.read` |
| `dispatchOps` | `dispatch.consignment_notes.read`, `dispatch.consignment_notes.manage` |

| Role | Grants |
|---|---|
| Company Owner | `tenant.admin` (implies every key above). Its explicit bundles are redundant and stay, with `tasksTeam` in place of `tasksManager`. |
| Administrator | `tenant.admin` |
| Office Administrator | `tenant.admin` (its explicit read bundles are redundant and stay) |
| Senior Manager | `tasksTeam`, `directory`, `approver`, `crmManager`, `invRead`, `dispatch.consignment_notes.read`, `ordersRead`, `ordersTeamScope` |
| Sales Manager | `tasksTeam`, `directory`, `approver`, `crmManager`, `invRead`, `ordersFull`, `ordersTeamScope` |
| Accounts Manager (new, rank 20) | `tasksTeam`, `directory`, `approver`, `accountsRead`, `orders.orders.manage` |
| Purchase Manager | `tasksTeam`, `directory`, `approver`, `inventory.catalog.read`, `inventory.catalog.manage`, `inventory.stock.read` (new), `inventory.stock.manage` |
| Dispatch Manager | `tasksTeam`, `directory`, `approver`, `dispatchOps`, `orders.orders.read`, `orders.orders.read_all`, `inventory.stock.read` |
| HR Manager | `tasksTeam`, `directory`, `approver`, `identity.users.update` |
| Team Lead | `tasksTeam`, `directory`, `approver`, `crmLead`, `ordersExec`, `ordersTeamScope` |
| Sales Executive | `tasksMember`, `crmExec`, `ordersExec` |
| Accounts Executive (new, rank 50) | `tasksMember`, `accountsRead` |
| Dispatch Executive | `tasksMember`, `dispatchOps`, `orders.orders.read`, `orders.orders.read_all` |
| Purchase Executive | `tasksMember`, `invRead` (new) |
| Office Executive | `tasksMember` |
| HR Executive | `tasksMember`, `directory` (new) |

After this table no seeded role below the Administrator tier holds `crm.leads.read_all`, `orders.quotations.read_all` or `tasks.work_items.read_all`, and only the dispatch and accounts roles hold `orders.orders.read_all`.

Why each change:
- **Senior Manager, Sales Manager: `read_all` to `read_team`** on leads, quotations, orders and tasks (V4), plus the unassigned pool (V5).
- **Team Lead gains `crm.leads.assign`:** the owner's ruling that the team lead reassigns a leaver's leads. Gains `ordersExec`: a team lead also sells, and today can see a report's order but cannot open its invoice or revise the quotation. A manager can do at least what their reports can.
- **Every manager and Team Lead: `tasks.work_items.read_all` to `read_team`.** Today a Team Lead holds neither and cannot see the team's tasks.
- **Accounts Manager and Accounts Executive are new.** The catalogue has no accounts function, so nobody below the Administrator tier can be given "see every order, payment and invoice" without also getting sales or dispatch powers.
- **Purchase and HR executives** get read access to their own function's records (inventory; the people directory). Purchase Manager gets the stock read it needs to see what it writes.

Not changed here, and why: who may add users (ADR 0069 D11, an owner ruling) and who may deactivate them (the Administrator tier, through `tenant.admin`) stay as they are.

---

## 4. Flows

### 4.1 Joiner

1. A member of the Administrator tier (or platform staff) creates the member (`POST /users`, with the optional new `manager_id`).
2. They assign the role or roles.
3. If no manager was given, the screen asks for "Reports to" for anyone below the Administrator tier.
4. From the member's first request: own scope, or team scope if a role carries `read_team`. Their manager chain sees their records at once.
5. Recorded: member created, role assigned, the first reporting-line history row.

### 4.2 Leaver

1. A member who may deactivate them opens the leaver. The screen shows what they hold: leads (open, customers, lost), pending reminders, open tasks, direct reports.
2. The actor gives the reason and, if they wish, picks who takes over. Skipping is allowed.
3. `POST /users/{id}/deactivate` runs first and always succeeds whatever the leaver holds. Their sessions end.
4. If a successor was picked: `POST /crm/leads/bulk-assign` and `POST /tasks/work-items/bulk-reassign` with the leaver as the source, repeated while the answer says some remain.
5. If skipped: the records stay with the leaver and stay visible to the leaver's chain. The effective manager is notified ("N records of X need a new owner"), receives the leaver's due reminders, and sees the handover queue on Home.
6. The team lead reassigns from the queue, one record or all at once, to themself or anyone in their team.
7. From then on the new owner's chain sees the records. Every record still shows the leaver's name against what they did.

### 4.3 Leaver who managed people

Steps 1 to 7 above, and:

8. The screen lists the direct reports with the leaver's effective manager pre-selected as their new manager.
9. If confirmed: `POST /users/{id}/reports/transfer`. Each report is decided by the same rules as a single manager change; a report that cannot move (the new manager does not outrank them) is returned as skipped.
10. If skipped: the reports keep their link, the managers above still see them, approvals go to the effective manager, and the members list flags them until someone moves them.

### 4.4 Mover (new manager or team)

1. The actor opens the move. The screen shows the mover's leads and asks: keep them with the mover, or hand them over to someone in the old team first.
2. If handing over: the bulk transfer runs first, while the old chain can still see the leads.
3. `PUT /users/{id}/manager`. A history row is appended.
4. From the next request the new chain sees the mover's remaining records and the old chain does not.

### 4.5 Role change

1. Roles are assigned or revoked as today; the member's next token carries the new permissions.
2. If the member loses the CRM permissions while holding leads, the screen offers the handover of 4.2 step 4.

### 4.6 Rehire

1. `POST /users/{id}/reactivate`. The member returns with the same manager, roles and still-assigned records.
2. If their manager has left meanwhile, the effective manager applies and the list flags them.

---

## 5. API contract changes

### 5.1 Changed behaviour on existing routes

| Route | Change |
|---|---|
| Orders: `POST quotations/{id}/revise`, `/approve`, `/reject`; `POST orders/{id}/token-payment`, `/confirm`, `/pack`, `/invoice`, `/cancel`, `/complete`, `/payments`, `/credit-notes` | Outside the caller's scope: 404 `quotation_not_found` / `order_not_found`, nothing runs (W1). `cmd/api/orders_scope_integration_test.go:217-225` flips to 404 and zero new payments. |
| `POST /orders/quotations` | The lead must be in the caller's quotation scope: else 404 `lead_not_found` (W3). |
| Dispatch: both `GET` consignment-note routes, create, and the four transitions | Follow the order's scope (N-9). Outside it: 404 `consignment_note_not_found`, or the answer for an unknown order. |
| Tasks: `GET /tasks/work-items/{id}` and `/start`, `/complete`, `/cancel`, `/reassign` | Scoped: 404 `work_item_not_found` outside it. |
| `GET /tasks/work-items`, `/dashboard` | Three tiers. Own includes "assigned by me". `include_team=true` needs `read_team` or `read_all` and counts the caller's scope. |
| `POST /tasks/work-items`, `POST` and `PATCH /tasks/series` | Target rule W5: 422 `assignee_not_eligible`. |
| `POST /tasks/work-items/{id}/reassign` | Target rule W5: 422 `assignee_not_eligible` replaces 403 `reassign_forbidden` and 422 `assignee_inactive`. |
| `POST /crm/leads/{id}/assign` | Allowed in every stage (W6). Target rule W5: 422 `assignee_not_eligible`. Moves pending reminders (W7). |
| `GET /crm/leads`, `GET /crm/leads/{id}` | Unassigned leads visible with `crm.leads.read_unassigned`. New list filter `assignee_status=inactive` (the handover queue). |
| `GET /crm/reminders` and reminder actions | Follow the lead's scope, not the reminder's assignee. |
| Every CRM route | A scope that cannot be resolved is 500, not an empty scope (N-5). |
| `PUT /users/{id}/manager` | Also refuses a tree deeper than 64 in total (H8); same code. Replacing an inactive manager needs no authority over them (L8). |
| `POST /users` | New optional `manager_id`, decided by the same rules as `PUT /users/{id}/manager`. |
| `GET /users` | New filters `reports_to={id}` (direct reports, any status) and `manager=none|inactive`. |
| `GET /users/search` | Returns only members the caller may assign that kind of work to (W5). |
| `GET /tenants/{tenantId}/audit/events` | New filters `actor={membershipId}`, `from`, `to`. Leaves out `platform.scope.read` rows (P5). |
| Permission-request approve, deny, queue | "The requester's manager" is the effective manager (W10). |
| Any request with a foreign `X-Tenant-Id` | Needs `X-Tenant-Scope-Reason`: else 400 `tenant_scope_reason_required` (P3). Writes one audit row (P4). |
| Every team-scope read | The team now includes inactive members and their subtrees (H4). |

### 5.2 New routes

| Route | Gate | Body and answer |
|---|---|---|
| `POST /api/v1/crm/leads/bulk-assign` | `crm.leads.assign` | `{ to_assignee_membership_id, reason, lead_ids[] (up to 500) }` or `{ to_assignee_membership_id, reason, from_assignee_membership_id, stages[]? }`. One transaction of at most 500 leads. Answer 200 `{ batch_id, assigned, skipped: [{ lead_id, code }], remaining }`. A lead outside the scope is skipped as `lead_not_found`. A source member outside the scope is 403. A target that fails W5 is 422 for the whole call. A lead already with the target counts as assigned and writes no history row. Replays by `X-Command-Id`. |
| `GET /api/v1/crm/leads/handover-summary?assignee={id}` | `crm.leads.read` | Counts of that member's leads by stage and their pending reminders, within the caller's scope. A member outside the scope is 403. |
| `GET /api/v1/crm/leads/{leadId}/assignments` | `crm.leads.read` + the lead's scope | The assignment history of the lead. |
| `GET /api/v1/crm/leads/{leadId}/calls` | `crm.leads.read` + the lead's scope | The call logs of the lead. |
| `POST /api/v1/tasks/work-items/bulk-reassign` | `tasks.work_items.reassign` | `{ from_assignee_membership_id, to_assignee_membership_id, reason }`: the open work items of the source that are in the caller's scope. Same answer shape as the lead call. |
| `GET /api/v1/tasks/work-items/handover-summary?assignee={id}` | `tasks.work_items.read` | Count of that member's open work items within the caller's scope. |
| `POST /api/v1/users/{userId}/reports/transfer` | `identity.users.update` | `{ manager_id?, reason }`; without `manager_id`, the member's effective manager. Works for an active or inactive `{userId}`. One transaction under the authority lock; each report decided as a single manager change. Answer 200 `{ moved: [], skipped: [{ user_id, code }] }`. |
| `GET /api/v1/users/{userId}/reporting-history` | `identity.users.view`, or self | The reporting-line history of the member. |
| `GET /api/v1/users/names?ids=` | any of the record-read permissions (as built, see section 10) | Up to 100 ids. `{ names: [{ id, display_name, is_active }] }`, inactive members included, nothing else (V11). Built in G4d. |
| `GET /api/v1/platform/audit/access` | `platform.audit.view` | Platform-access rows, filtered by operator, company and time. |

Each new write answers through `httpanswer.Answer` or is listed in ADR 0074 section 4 as answering its own envelope (the three bulk calls do). Each new route gets its OpenAPI operation and its row in the route gate table.

### 5.3 Shared code

- One tree reader at the composition root replaces `tasksHierarchyAdapter.ListSubordinateMembershipIDs`: `Subtree(tenant, member)` returning `(id, active, depth)` rows, and `EffectiveManager(tenant, member)`. Tasks, CRM, Orders and Dispatch all use it through their own small interfaces.
- `leadscope.Scope` gains "sees unassigned" (CRM only). The resolver stays the one place permissions become a scope; Tasks and Dispatch resolve through it with their own permission names.
- Dispatch reaches the order's lead through one more composition-root bridge (order id to lead id), the same shape as the two existing bridges.

---

## 6. Data and migration needs

Everything is additive. No column is dropped, no row is deleted or rewritten, and (pre-launch) nothing is backfilled: development databases are re-seeded.

| Change | Detail |
|---|---|
| Permission catalogue | Add `crm.leads.read_unassigned`, `tasks.work_items.read_team`, `platform.audit.view` (platform-reserved, in `platformReserved`). `tenant.admin` implies the first two automatically. |
| Role catalogue | The grants of section 3; two new roles, Accounts Manager (20) and Accounts Executive (50), with their names in `role.SystemRoles`. |
| `identity.reporting_line_history` (new) | `id`, `tenant_id`, `membership_id`, `previous_manager_id` (null), `manager_id` (null when cleared), `changed_by_membership_id` (null for an operator), `act_operator_id` (null), `reason` (up to 500 characters), `batch_id` (null), `changed_at`. Row-level security by tenant. The application role gets SELECT and INSERT only. Index `(tenant_id, membership_id, changed_at DESC, id DESC)`. Built in G4d. |
| Trigger on `identity.tenant_memberships.reports_to` | Refuses a cycle or a chain over 64 on INSERT and UPDATE (H8). |
| `crm.assignment_history.batch_id` | New nullable uuid, set by the bulk call. |
| Indexes | `crm.reminders (tenant_id, lead_id)` if absent; `tasks` work items `(tenant_id, assigned_by_membership_id)`; `common.audit_log_entry (tenant_id, user_id, occurred_at_utc DESC)`. Each is checked with EXPLAIN on the shipped statement, as the orders list indexes were. |
| Audit action | `platform.scope.read` rows in `common.audit_log_entry`, with the existing operator columns. No schema change. |
| `MaxReportingDepth` | One exported constant (64) used by the command, the trigger's comment and the read query. |
| Deferred (F3) | `owner_membership_id` on orders and quotations. Not built now. |

---

## 7. Test matrix

The Go implementer covers every row. "http" means the `cmd/api` integration suite; "sql" means an integration test of the statement itself.

### Hierarchy

| # | Case | Expect |
|---|---|---|
| H-1 | sql: a report three levels down | in the subtree |
| H-2 | sql: an inactive member in the middle of a chain | included, and so are the members under them |
| H-3 | sql: an inactive leaf | included, flagged inactive |
| H-4 | sql: a root with no manager and no reports | subtree is the member alone |
| H-5 | sql: a manager in another company | cannot be written (foreign key); the walk never leaves the company |
| H-6 | sql: a cycle seeded by raw SQL with the trigger disabled | terminates, distinct ids, counter raised |
| H-7 | sql: a chain deeper than the cap seeded by raw SQL | cut at the cap, counter raised |
| H-8 | sql: raw SQL that would close a cycle, trigger enabled | refused by the trigger |
| H-9 | command: manager = self; a direct report; a report two levels down | 422 `manager_not_eligible` |
| H-10 | command: a deep subtree moved under a deep chain, total over 64 | 422 `manager_not_eligible` |
| H-11 | sql benchmark: 5,000 members, whole tree | within the F2 budget |
| H-12 | effective manager: active parent; inactive parent with active grandparent; none active | parent; grandparent; Company Owner |

### Read scope

| # | Case | Expect |
|---|---|---|
| V-1 | Sales Executive: leads, quotations, orders, payments, invoice | own only; a peer's record is 404 |
| V-2 | Team Lead | sees reports' records; another Team Lead's team is 404 |
| V-3 | Sales Manager with two levels under them | sees both levels; another Sales Manager's subtree is 404 (pins N-6) |
| V-4 | Senior Manager | as V-3 for their subtree |
| V-5 | a member given `read_all` by override, whatever their role | sees all (permissions, not role names) |
| V-6 | Dispatch Executive | every order; 403 on CRM and quotation routes |
| V-7 | Accounts Executive | every order, payment and invoice; 403 on CRM and quotation routes |
| V-8 | Company Owner, Administrator, Office Administrator | all, in every module |
| V-9 | platform user under the operator scope; impersonation session | all; the first is read-only |
| V-10 | unassigned lead | visible to all and to `crm.leads.read_unassigned`; 404 to a Team Lead and a Sales Executive |
| V-11 | consignment note, by order and by id | dispatch sees it; a rep given the read permission by override sees only notes of orders in their scope; otherwise 404 |
| V-12 | reminders after the lead moved to another team | the old Team Lead no longer lists the old reminders of that lead |
| V-13 | tasks: own (assigned to me, assigned by me), team, all | each tier lists exactly its set; a work item outside it is 404 by id |
| V-14 | tasks dashboard with `include_team` | counts the caller's scope; 403 without `read_team` or `read_all` |
| V-15 | `?assignee=` naming a member outside the scope | 403 for a real and an unknown id |
| V-16 | names lookup for an inactive member, by a Sales Executive | name and `is_active: false`; no other field |
| V-17 | team scope after a report is deactivated | the leaver's leads, quotations and orders are still listed and readable (pins N-3) |

### Writes

| # | Case | Expect |
|---|---|---|
| W-1 | each of the 11 Orders writes on a record outside the scope | 404, body identical to an unknown id; no row written |
| W-2 | W-1 with the record in a wrong state | still 404, never 409 |
| W-3 | each Orders write inside the scope | as before |
| W-4 | a rep whose lead was reassigned writes on its quotation and order | 404 |
| W-5 | create a quotation on a lead outside the scope; on an unknown lead | 404 `lead_not_found`, identical |
| W-6 | Team Lead changes the stage of a report's lead | 200; the actor stamp is the Team Lead |
| W-7 | tasks start, complete, cancel, reassign outside the scope | 404 |
| W-8 | lead assign to: an unknown id, an inactive member, a member outside the team | 422 `assignee_not_eligible`, identical |
| W-9 | lead assign to a member of the team; by an all-scope actor to anyone active | 200 |
| W-10 | assign a converted lead and a lost lead | 200; a stage change on them is still 409 |
| W-11 | consignment-note transition outside the order's scope | 404 |
| W-12 | the tree reader fails during a CRM request | 500 and an ERROR log, not an empty list |
| W-13 | assignment moves pending reminders; the event moves linked open tasks | both now assigned to the new owner; sent reminders and finished tasks unchanged |

### Lifecycle

| # | Case | Expect |
|---|---|---|
| L-1 | deactivate a member who holds open leads, tasks and reports | 200; nothing blocks it; no assignee and no `reports_to` changed |
| L-2 | after L-1 | the leaver's records are visible to their Team Lead and every manager above, not to peers |
| L-3 | the leaver's manager is also inactive | the next active manager above sees the records |
| L-4 | bulk assign from the leaver | every lead has a history row with one `batch_id`; the new chain sees them; a different old chain gets 404 |
| L-5 | bulk assign with ids outside the scope | those are skipped as `lead_not_found`; the rest are applied |
| L-6 | bulk assign replayed with the same `X-Command-Id` | the stored answer; no second run |
| L-7 | after reassignment and deactivation | lead, quotation, order and call-log actor stamps still carry the leaver's id; the names lookup resolves it |
| L-8 | reports transfer from an inactive manager by an actor who does not outrank that manager | moved (ADR 0069 D3 amendment) |
| L-9 | reports transfer to a manager who does not outrank a report | that report is skipped `manager_not_eligible`; the others move |
| L-10 | reports not transferred | the manager above still sees them; a permission request from one of them can be decided by the effective manager |
| L-11 | mover: `PUT manager` | on the next request the new chain sees the mover's records and the old chain gets 404 |
| L-12 | reactivate | same manager and still-assigned leads; reassigned leads are not returned |
| L-13 | reporting-line history | one row per set, clear and transferred report; the application role cannot UPDATE or DELETE it |
| L-14 | audit feed filtered by an inactive member | their actions are returned to an Administrator; a Team Lead gets 403 |

### Platform and seeds

| # | Case | Expect |
|---|---|---|
| P-1 | a platform user's GET under the operator scope | one `platform.scope.read` row with operator, company, route and reason |
| P-2 | the operator scope without a reason | 400 `tenant_scope_reason_required` |
| P-3 | the company audit feed; the platform access feed | the first leaves the rows out; the second returns them and needs `platform.audit.view` |
| P-4 | a platform member without `platform.tenants.view` sends `X-Tenant-Id` | refused as today |
| S-1 | catalogue test | pins section 3.2, including: no role below the Administrator tier holds `crm.leads.read_all`, `orders.quotations.read_all` or `tasks.work_items.read_all`; only dispatch and accounts roles hold `orders.orders.read_all`; Team Lead holds `crm.leads.assign` |
| S-2 | architecture tests | no cross-module imports; one scope resolver; every new route has its OpenAPI operation and gate row |

---

## 8. Rejected alternatives

| Alternative | Why not |
|---|---|
| A Salesforce-style role tree drives visibility | It needs a role per team. Roles are LeadKart's to create, so a company could not model its own teams. The manager link already exists and is maintained. |
| Territory drives visibility | Assignment already says who owns a lead. Territory would be a second, competing answer; it can be added later as a routing input without touching visibility. |
| Sales and Senior Managers keep see-all (today, N-6) | Breaks least privilege as soon as a company has two regions, and a departing manager walks out with every customer. The tree gives a sole head of sales the same sight with no special rule. |
| A setting for how many levels down a manager sees (Dynamics offers one) | No real organisation hides a team from its manager's manager. One more setting, one more way to get it wrong. |
| Dotted-line or matrix managers | Two managers means two chains to audit for every record. Workday and Dynamics keep it out of default security too. Per-member overrides cover the real cases. |
| Peers on a team see each other's leads | The owner's reason for scoping at all is that reps compete. It can become a company setting later; it is additive. |
| Leave inactive members out of the walk (today, N-3) | A leaver's customers vanish from their team lead until someone with company-wide sight notices. |
| Move a leaver's leads to their manager automatically | The owner said the team lead reassigns. An automatic move writes an assignment nobody made, fills the manager's own list, and cannot be undone on a rehire. The effective manager gives the same continuity without a rewrite. |
| Refuse deactivation until records are reassigned | Ending access must never wait for cleanup. Every mainstream CRM lets the prompt be skipped. |
| Re-parent reports automatically when a manager leaves | Same reasons as the automatic lead move. The effective manager covers sight and approvals in the meantime. |
| Clear `reports_to` on deactivation | It destroys the link that keeps the leaver's records in their old chain, and the team structure for a rehire. |
| Give orders their own owner (a salesperson on the order) | Two owners per customer that can drift apart. A new account owner must see the customer's whole history; "controlled by parent" gives that. Sales credit is attribution, which is already kept. |
| Reminders and consignment notes keep their own scope | Reminders by assignee leak a transferred customer's notes to the old chain. Consignment notes company-wide leak order existence to anyone given the permission by override. One rule for everything on a lead is simpler and tighter. |
| Orders writes stay company-wide (option (b) of N-1) | A rep keeps write power over a customer that was taken away from them, and the 204/404/409 answers reveal existence and state. CRM already narrows writes. |
| 403 for a record outside the scope | It confirms the record exists. ADR 0044 and 0075 already chose 404. |
| A closure table now | 5,000 members is a few milliseconds for the recursive query. A closure table adds a second structure to keep consistent under the authority lock for no measured gain. Trigger in F2. |
| Cache the subtree between requests, or put it in the token | A revoked team would keep its sight until the entry or token expired. Resolving per request costs one indexed query. |
| A separate table for platform-access rows | The audit table already has the operator columns, the indexes and the append-only guarantees. One predicate keeps the rows out of the company feed. |
| Let HR Managers deactivate members by default | Who adds users is an owner ruling for the Administrator tier; offboarding stays with the same tier until the owner says otherwise. A company can grant it to a named member. |

---

## 9. Open questions

Only business choices with no industry default. Each has a default that holds until the owner rules.

1. **Should a company see when LeadKart staff looked at its data?** Enterprise vendors show it to the customer (Google Access Transparency); most smaller products keep the log internal. *Default now:* logged for LeadKart's Super Admin only, left out of the company's own activity feed. Showing it later is one predicate.
2. **Does the default catalogue need a longer sales ladder at launch?** The tree works at any depth, but a manager must outrank their report, and the seeded ranks give a sales chain of Executive, Team Lead, Sales Manager, Senior Manager. A company with area, regional, zonal and national managers needs more rungs, which only LeadKart can add (ranks 11 to 29 are free). *Default now:* not seeded; added when a customer needs them.
3. **After a customer is moved to another rep, does the first rep keep any view of the sales they made?** This is a commission question and companies differ. *Default now:* no. The first rep loses access with the lead; their name stays on every quotation, order and payment they made, so a later "my past sales" report can be built on that attribution without reopening the records.

---

## 10. Implementation status

### Phase A: built (branch `feat/g4a-hierarchy-foundation`)

| Rule | Where it lives |
|---|---|
| H1 to H5, H8, H9 (tree, rank is not visibility, subtree, inactive included, effective manager, cycle and depth refused at write, guarded read) | `internal/common/hierarchy`; `internal/common/hierarchy/hierarchypg` (the `CYCLE` query, ERROR log, `leadkart.hierarchy.walk_truncated`; G4e moved it out of `cmd/api/hierarchy_reader.go`); migration `20261126000004_identity_reporting_line_guard.sql` (trigger); `authorityFacts.rejectManagerCycle` counts the manager's depth plus the subtree height (`membership.Repository.GetSubtreeHeight`); tests `cmd/api/hierarchy_reader_integration_test.go` (H-1 to H-8, H-12, the 5,000-member read) |
| V1, V3 to V5 (the scopes, the see-everything set, the managers on the tree, the unassigned pool) | `leadscope` + `authn.ResolveLeadScope` (resolver API above); the permission keys; the seed table |
| Section 3 (default grants), S-1 | `internal/identity/app/seed/role_catalog.go`; `TestDefaultRoleCatalog_*` pins section 3.2, including "no role below the Administrator tier holds `crm.leads.read_all`, `orders.quotations.read_all` or `tasks.work_items.read_all`; only dispatch and accounts roles hold `orders.orders.read_all`" |
| L1, L2 (deactivation never blocked, rewrites nothing) | already true of `DeactivateUser`; pinned by `TestHTTP_LeaverLifecycle_*` and `TestHTTP_CrmLeads_TeamScopeFollowsPermissions` |
| L8, ADR 0069 D3 amendment | `POST /users/{userId}/reports/transfer` (`command.TransferReportsHandler`); `authority.Actor.mayUnlinkManager` lets an actor replace the manager link of a member whose manager is inactive without authority over that manager |
| W10, ADR 0069 D8 amendment | `authority.Member.WithEffectiveManager`; the approve, deny, view-gate and approver-queue paths (`authorityFacts.withEffectiveManager`; the queue SQL walks through inactive members) |
| P1 to P5 (platform staff) | `X-Tenant-Scope-Reason` required on foreign entry (`authn.applyScope`, 400 `tenant_scope_reason_required`, answered before the tenant lookup); one `common.audit_log_entry` row per accepted request (`authn.TenantScope` + `cmd/api/platform_access_audit.go`); `GET /api/v1/platform/audit/access` gated by `platform.audit.view`; the company feed leaves the rows out |
| N-5 | CRM `assigneeScope` returns an error, the handlers log it and answer 500 (`scopeOr500`) |
| N-7 | `authn.MemberKey` + `PublicChainConfig.MemberKey`: the global limiter keys a verified signed-in request by member, anonymous and credential routes by client address; the docs and `docker/.env.example` say the trusted proxy is the BFF's exact `/32` |
| N-10 | `docs/BFF_API_CHANGES.md` reworded |

Decisions taken while building, where the draft left room:

* **P4 writes a row for writes too** (`platform.scope.write`, next to `platform.scope.read`): the draft's headline is "every request a platform user runs in a foreign company writes one audit row", and a write's command audit row carries the operator but not the reason. Both actions are left out of the company feed.
* **F2 measured**: the whole tree of a 5,000-member company (fan-out 8) reads in about 16 ms best-of-20 in the integration test container, row-level security evaluated per row (the 5 ms budget stays the target on production hardware; the closure-table trigger of F2 is unchanged). The planner needs statistics on `identity.tenant_memberships`: on a freshly seeded table without `ANALYZE` the same read took about 420 ms because it priced the tenant index as a few rows. Autovacuum does that in a real database.
* **The transfer's `reason`** is required and validated, and is kept with the reporting-line history (built in G4d).

### G4d: the identity items Phase A deferred, built (branch `feat/g4d-identity-lifecycle`)

| Rule | Where it lives |
|---|---|
| L12 reporting-line history | migration `20261126100001_identity_reporting_line_history.sql` (RLS, append-only: the application role holds SELECT and INSERT only, `pg.TablePrivilegeExceptions`); `membership.ReportingHistory` + `adapters.ReportingHistoryPG`; written inside the transaction of `AssignUserManager`, `RemoveUserManager`, `TransferReports` and `CreateUser` (`app/command/reporting_history.go`); a change that leaves the link as it was writes no row |
| `GET /users/{userId}/reporting-history` | `identity.users.view` or the member themself, the gate of `GET /users/{userId}`; keyset, newest first; readable for a leaver; `app/query/reporting_history.go` |
| The transfer's `reason` | stored on every row the call writes, all sharing one `batch_id`; bounded to 500 characters (`reason_too_long`, `reason_invalid_characters`, field-named like the commerce text limits) |
| `POST /users` `manager_id` | decided by `authority.Actor.MayReplaceManager` + `rejectManagerCycle` before any write (a refusal creates nobody), first history row written with the member (`CreateUserHandler.placeUnderManager`) |
| `GET /users` filters | `reports_to` (any status unless `status` is named), `manager=none\|inactive` (the leaver screen's flag), `role`; one filtered statement (`ListMembershipsFilteredPage`); the plain listings keep the ADR 0038 partial-index path |
| `GET /users/names` (V11) | `query.ResolveMemberNamesHandler` over `MemberNamesPG`; `{id, display_name, is_active}` only, inactive members included, unknown and foreign ids absent |
| Audit feed `actor`, `from`, `to` (A3) | `audit.TenantFilter`; the actor is resolved to the acting person inside the company in the same statement; index `idx_audit_tenant_user_time` (migration `20261126100002_audit_log_tenant_user_index.sql`, EXPLAIN-checked by `TestAuditReaderPG_ActorFilterUsesTheTenantUserIndex`) |
| `GET /users/search` (W5, 5.1) | bounded inside the statement to the caller's CRM lead scope (`authn.LeadScopeInput` + `leadscope.Resolve`) |

Decisions taken while building, where the draft left room:

* **Who changed it, for platform staff.** The draft's `changed_by_membership_id` (null for an operator) and `act_operator_id` are both columns; the operator of an impersonation session or the platform person of an operator-scope write is stored in `act_operator_id` (`authority.Actor.OperatorPersonID`, from the token's actor claim or subject) and never leaves the platform: the company-facing answer says `by_support` and nothing more, the rule the activity feed already follows.
* **`GET /users/names` gate.** The draft said "any signed-in member". The route honours `X-Tenant-Id`, and the scope-classification gate allows that only behind a permission, so the gate is "any of the record-read permissions" (`identity.users.view`, `identity.tenants.view`, `crm.leads.read`, `tasks.work_items.read`, `orders.quotations.read`, `orders.orders.read`, `dispatch.consignment_notes.read`, `inventory.stock.read`): whoever can see a record that carries an actor stamp can resolve the name on it. No new permission key.
* **`reports_to` lists every status by default.** "Direct reports, any status" (5.1): a leaver's reports must show whatever their status, so with `reports_to` and no `status` the listing is `all`; `status` still wins when named.
* **The audit actor is a membership, the stored actor is a person.** The filter takes the membership id the web already holds and the SQL resolves it through `identity.tenant_memberships` of the same company, so another company's membership matches nothing. Rows an operator wrote under an impersonation session carry the operator's person and are therefore not part of a member's trail, as the feed already hides them.
* **Not built:** the audit-feed filters on the platform-access trail (`GET /platform/audit/access`) already had `operator`, `tenant`, `from`, `to` in Phase A; nothing was added there.

### Phase B, G4c: built (branch `feat/g4c-orders-dispatch`)

| Rule | Where it lives |
|---|---|
| W1, N-1 (every Orders write checks the scope first; 404 out of scope; the command never runs; the credit note uses the caller's scope) | `internal/orders/ports/order_request_parsing.go` `requireOrderInScope` / `requireQuotationInScope`, called by the ten order and quotation writes in `http.go` after the 400 checks and before the command; tests `TestHTTP_OrdersWrites_OutsideTheScopeAre404AndNeverRun` (W-1: all eleven writes, body identical to an unknown id, state and payments unchanged), `TestHTTP_OrderSubResources_FollowTheOrderLeadScope` (W-4, flipped from 204 to 404) |
| W2 (answer order 401, 403, 400, 404, then 409/422) | the guards sit after route permission, id and body decoding and before the command, so state and validation answers are given only for a record inside the scope |
| W3 (create under a parent needs the parent in scope) | quotation create: `Leads leadscope.LeadSource` on the Orders `Application`, 404 `lead_not_found`, identical to an unknown lead (`TestHTTP_QuotationCreate_NeedsTheLeadInScope`, W-5); consignment-note create: 404 `order_not_found` |
| V2, functional all | dispatch and accounts roles hold `orders.orders.read_all`, so list, detail, payments, invoice and consignment notes are company-wide for them and nothing else is (`TestHTTP_FunctionalAll_DispatchAndAccountsSeeEveryOrder`, V-6, V-7: 403 on quotation routes) |
| N-9, W11 (consignment notes follow their order's lead scope) | `internal/dispatch/ports/scope.go` (`orderInScope`, `requireNoteInScope`); the order-to-lead bridge `orderLeadLookup` in `cmd/api/leadscope_bridge.go` bound to `dispatchapp.Application.OrderLeads`; both GETs, create and the four transitions; tests `TestHTTP_ConsignmentNotes_FollowTheOrderLeadScope` (V-11, W-11), `TestNotes_OutsideTheOrdersScopeAreNotFoundAndNoCommandRuns` |
| N-8 | no build; the trigger is in F3 below |

Two decisions taken while building. A consignment note for an order that does not exist answers 404 `order_not_found` for every caller, the all-scope caller included (the create looks the order up; the review of the whole feature kept this as the better rule). The check runs before the command and outside its transaction (W8): a reassignment between check and write is accepted.

### G4 review fix wave, scope half (branch `fix/g4-review-scope`)

| Finding | What changed |
|---|---|
| I-1, P3, P4 | The reason and the access row cover the PATH door too: an operator reaching a company through `/tenants/{tenantId}/...` (profile, statutory, settings, the lifecycle routes, the audit feed) with no `X-Tenant-Id` still needs `X-Tenant-Scope-Reason` (400 `tenant_scope_reason_required`, before the permission gate) and leaves one `platform.scope.read` or `platform.scope.write` row. The company's own people and the operator in their own company leave none. `authn.TenantScope` now builds its request holder on every request. M-13: the reason also refuses control, format and bidi characters (`humantext`). |
| I-2, L7 | A task reassignment makes the reassigner the assigner (`ReassignInBatch`, persisted): the W7 move stamps the lead's reassigner, the bulk call the manager. The previous holder, who was both assignee and assigner of a self-assigned task, loses "assigned by me" with the task. `created_by` stays the permanent stamp; V7 (attribution) is unchanged because the event records who reassigned. |
| I-3, M-9, lifecycle I-1 and I-2 | W8 as written is now true. `UpdateByID` of work items and of reminders loads `FOR UPDATE` with an explicit tenant predicate, and the work-item write is conditional on the loaded state (a conflict, never a silent overwrite). The target of a task reassignment is decided before the update transaction opens and returned inside the closure only after the scope guard (404, then 422), so no second pool connection is taken while the work item's is held. The reminder move on a lead reassignment lists inside the assignment's transaction (`ListPagePending` joins it) and pages with an advancing keyset cursor. |
| M-1, M-5 | `LeadSource.AssigneeOf` returns `found`; an unknown lead is not an unassigned one, and quotation create answers 404 `lead_not_found` for it to every caller (`Scope.LeadAccess`). |
| M-2, V-14 | The Tasks dashboard counts follow the list's rule: the scope's members (leavers included) plus "assigned by me"; own counts include what the caller assigned. |
| M-3, W5 | A task reassignment's target rule is the resolved scope's `MayAssignTo`, as in CRM; the second tree walk is gone, so an own-scope actor reaches only themselves. |
| M-4, H8 | The reporting-line trigger takes the tenant authority advisory lock (`identity.authority:<tenant>`, migration `20261126100003`): concurrent writes that bypass the command are serialised. |
| M-6, N-7 | A second per-address bucket (10 times the general rate) counts signed-in requests only, next to the member bucket. N-7(a): production refuses a trusted-proxy range wider than one host unless the list carries `allow-wide-range`. |
| M-7, P4 | Reads under an impersonation token leave no per-request row; the session's start and end (outbox events naming the operator, company and reason, and edge rows naming the session and company; ADR 0087, not listed in the platform-access trail) are the trail for that door, and its writes carry the operator on their audit rows. |
| M-10 | Index `idx_tasks_work_items_tenant_assigned_by` (migration `20261126100004`), checked with EXPLAIN on the shipped predicate. |
| M-11, W2 | CRM reminder cancel answers 404 before 422 `reason_required`. |
| M-12 | A payment `external_reference` is unique per company, so a 409 on it confirms that the reference exists on some order of the company. Accepted: the answer carries no detail and the value is a bank reference the caller already holds. |
| M-14, F3 | One INFO line `scoped list` per scoped Orders or quotation list: `members_in_scope`, `lead_ids_bound`, `duration_ms`. The F3 trigger (50,000 ids or p95 above 150 ms) can now fire. |
| M-15, H9 | The upward walk never answers the member themself and reports a cycle or the depth cap through `walk_truncated`. |

### Phase A: deferred to Phase B or later (named, not forgotten)

* W1 to W9, W11 (every Orders, Tasks and Dispatch write follows the read scope; assignment targets; terminal-stage reassignment; reminders and tasks that move with a lead), the unassigned pool in the CRM data path, the bulk lead and task transfers, the handover queue and summaries (G4b, G4c). The resolver they need is above. **G4c has since built W1 to W3 and W11 for Orders and Dispatch (section above); the CRM and Tasks parts were built in G4b and G4e (sections below).**
* ~~L12 `identity.reporting_line_history` and `GET /users/{userId}/reporting-history`; `POST /users` `manager_id`; the `GET /users` filters (`reports_to`, `manager=none|inactive`); `GET /users/names`; the audit-feed filters `actor`, `from`, `to`; the reporting-line side of the leaver screen.~~ Built in G4d, above.
* The owner-column plan of F3 (N-8) stays a measured trigger, not a build.

### Phase B, G4b: built (branch `feat/g4b-crm-tasks`: CRM leads, reminders, Tasks)

| Rule | Where it lives |
|---|---|
| V5 the unassigned pool in the CRM data path | `crm.leads.read_unassigned` rides the lead scope (`resolveScope` in `internal/crm/ports/http.go`); the scope list carries `crmlead.UnassignedPool` (""), and the list SQL has `self_unassigned` (`crm_leads.sql`) |
| V6 reminders follow the lead | the list joins `crm.crm_leads` (`reminders.sql`, `PendingFilter.LeadAssigneeIn`); mark-sent and cancel check the reminder's lead (`reminderInLeadScope`); the `?assignee=` 403 probe on reminders is gone (it names the member a reminder reminds, the scope already narrows) |
| W4, W5 managers act downward; assignment targets | `command.AssigneeEligibility` runs after the lead's own scope check inside the command's transaction (404 before 422): a restricted caller's target must be `Scope.MayAssignTo`, an all-scope caller's an active member (the hierarchy reader answers nothing for a non-member); one answer `422 assignee_not_eligible` |
| W6 terminal-stage reassignment | `CrmLead.Assign` no longer refuses converted and lost leads; stage and temperature changes on them stay refused |
| W7 what moves with a lead | pending reminders of the previous assignee follow the lead in the assignment's transaction (`AssignLeadHandler.moveReminders`, `Reminder.Reassign`). Open tasks followed in G4e (see below) |
| L4 who is responsible meanwhile | `GET /crm/reminders?responsible=me` lists the reminders of the caller and of every leaver in scope whose effective manager is the caller (`responsibleFor`, `hierarchy.EffectiveManager`); in G4e the row itself names the manager (`responsible_membership_id`, see below) |
| L6 bulk reassignment (leads) | `POST /crm/leads/bulk-assign` (`BulkAssignLeadsHandler`, one transaction of at most 500, `assignment_history.batch_id`, migration `20261126000020`). The Tasks twin followed in G4e (see below) |
| Handover queue and summary | `GET /crm/leads?assignee_status=inactive`; `GET /crm/leads/handover-summary` (`crmlead.HoldingsReader`, two counts) |
| 2.3, W1 Tasks | `internal/tasks/ports/scope.go`: own (assigned to me plus assigned by me), team (`tasks.work_items.read_team`, the subtree), all; the detail and start, complete, cancel, reassign answer `404 work_item_not_found` outside the scope before the command runs; the reassign target follows W5; the dashboard's `include_team` counts the caller's scope |
| N-5 for Tasks | an unresolved scope is a 500 with an ERROR log, never an empty list |

Tests: `crm/ports` (`lead_team_scope_test.go`, `single_lead_access_test.go`, `bulk_assign_http_test.go`, `handover_http_test.go`), `crm/app/command` (`assign_lead_test.go`, `bulk_assign_leads_test.go`), `crm/domain` (`crmlead`, `reminder`, `assignmenthistory`), `tasks/ports/scope_test.go`, and the end-to-end `cmd/api/crm_handover_integration_test.go` (the pool, the target rule, a leaver's handover, the bulk transfer, work items by scope).

Still deferred after G4b: A1 to A4 history reads, L12 `reporting_line_history`, `GET /users/search` narrowed to eligible targets, `GET /users/names`, the Tasks bulk transfer, and the open-task move on `crm.lead_assigned.v1`. Everything in that list that belongs to CRM and Tasks was built in G4e below, except `GET /users/search` and the Identity items (L12, `GET /users/names`), which G4d owns.

### Phase B, G4e: built (branch `feat/g4e-lifecycle-completion`: what G4b deferred)

| Rule | Where it lives |
|---|---|
| One tree reader | `internal/common/hierarchy/hierarchypg` (`Reader`, `New`): the single Postgres implementation of `hierarchy.Reader` plus `InactiveMemberIDs`; `cmd/api` and `cmd/worker` both construct it. `cmd/api/hierarchy_reader.go` is gone. |
| L4 who is responsible meanwhile (the write) | `crm.reminders.responsible_membership_id` (migration `20261126000051`): the leaver's effective manager, written on the row while the assignee is inactive; `assigned_to_membership_id` never changes. The mature-lead scan writes it at creation (`MatureLeadScanWorker.WithCustody`, `CreateReminderCommand.ResponsibleMembershipID`); `ReminderCustodyWorker` (`crm.reminder_custody`, hourly, `jobs/custody.go`, `adapters/reminder_custody_pg.go`) keeps rows current when a member leaves, returns or their manager changes; `Reminder.Reassign` clears it. `?responsible=me` stays and also covers rows the sweep has not reached. |
| W7 second half: tasks follow the lead | `tasks.work_items.lead_id` (migration `20261126000050`, soft reference, set by the callback and follow-up auto-create paths); `crm.lead_assigned.v1` now carries `reason`; `LeadAssignedSubscriber` (`tasks/ports/subscribers`) calls `MoveLeadWorkItemsHandler`: open tasks held by the previous assignee move to the new one, each as a task reassignment with the lead reassignment's actor and reason. Replay-safe (it only moves tasks still held by the previous assignee). The event is consumed in `cmd/worker`, so the move lands within seconds of the reassignment, not in its transaction. |
| L6 for Tasks | `POST /tasks/work-items/bulk-reassign` (`BulkReassignWorkItemsHandler`, one transaction per task because the repository owns it, `batch_id` on each task's reassignment event) and `GET /tasks/work-items/handover-summary` (`CountOpenByState`). The selection rule, the 500 bound, the "remaining" count and the paging loop are `internal/common/bulktransfer`, shared with the CRM bulk transfer (`Pick`, `CheckSelection`, `Limit`). |
| A1 to A4 history reads | `GET /crm/leads/{id}/assignments` (`ListAssignmentHistoryHandler`; `assignment_history.batch_id`, actor, reason, from and to) and `GET /crm/leads/{id}/calls` (`ListCallLogsHandler`), newest first, cursor-paginated, both following the lead's scope (404 outside it) and keeping leavers on the rows; names are resolved by the client from membership ids. |
| W8 for Tasks | `command.Visibility` rides start, complete, cancel, reassign and the bulk call; the scope check runs inside the repository's `UpdateByID` closure on the row it has locked `FOR UPDATE` (the load takes the lock; the fix wave below made this true); the target of a reassignment is decided before the transaction and returned only after the scope guard, so the answer order (404, then the target 422, then the reason 422) holds without a second connection. The handlers' pre-read (`requireInScope`) is gone. |

Tests: `crm/app/jobs/custody_test.go`, `crm/adapters/reminder_custody_integration_test.go`, `crm/domain/reminder` (`StandInFor`), `crm/app/query/history_test.go`, `crm/ports/history_http_test.go`, `tasks/app/command` (`scope_in_tx_test.go`, `move_lead_work_items_test.go`, `bulk_reassign_work_items_test.go`), `tasks/ports` (`bulk_reassign_http_test.go`), `tasks/ports/subscribers/lead_assigned_test.go`, `tasks/adapters/lead_link_integration_test.go`, `common/bulktransfer`, and the end-to-end `cmd/api/lifecycle_completion_integration_test.go`. The `crm.lead_assigned.v1` to task move is covered by the subscriber test and the adapter integration test; no API http drives it because the API process does not consume events.

### Phase B, G4 fix wave (lifecycle half: branch `fix/g4-review-lifecycle`)

| Finding | Decision |
|---|---|
| I-3 reassignments leave a readable trail | Migrations `20261126100010` (`tasks.work_item_assignment_history`) and `20261126100011` (`crm.reminder_assignment_history`): append-only, RLS, written in the SAME transaction as the move by the repository, from the aggregate's event (`workitem.ReassignedEvent`, the new `reminder.ReassignedEvent` / `crm.reminder_reassigned.v1`). Reads: `GET /tasks/work-items/{id}/assignments`, `GET /crm/leads/{id}/reminder-assignments`, scope of the record, keyset. A consumer would have been eventually consistent and could lose the row; the same-transaction row cannot. |
| I-4 the custody column | (The fallback walk described here was replaced by a membership-event refresh in the final fix wave, below.) Kept as a DERIVED PROJECTION (path a): H5 is amended above. `?responsible=me` is `assigned_to IN (me) OR responsible_membership_id = me`, served by `idx_crm_reminders_pending_responsible_due`: one query, no walk per leaver. The projection is current at creation (the mature-lead scan) and within the sweep interval (`ReminderCustodyInterval`, one hour) after a deactivation or a manager change; for the leavers the sweep has not reached yet, the read finds their reminders with no projection (`PendingFilter.WithoutStandIn`, one query) and resolves only those leavers by the live walk, so the manager sees a leaver's reminders at once, and the walk costs nothing once the sweep is current. Dropping the column (path b) would have kept the N+1 walk on every Home load. No event: nothing reacts to it. |
| I-5 one bulk transfer | `common/bulktransfer`: `Parse` (400: target, ids, source, selection, over 500), `Validate` (422: reason required, too long, U+0000, source equals target), `Result[ID]`/`Skip[ID]`; one count name, `assigned`, in CRM and Tasks (ADR 0074 line 40 stands); a record already with the target counts as assigned in both. Transactions differ on purpose and are documented on `Result`: CRM is ONE all-or-nothing transaction (a move, its history row and its reminders are one unit); Tasks is one transaction per task (one aggregate, no cross-row invariant, a stuck task never holds 500 locks, a repeat is safe). `reason_required` is 422 everywhere, the reports transfer included. The reports transfer keeps its own list envelope (`moved` is a list of ids there, not a count). |
| I-6 reason bounds | One limit for every module: 1000 bytes, no U+0000, in the shared parse and in `WorkItem.ReassignInBatch`; `textlimit.ErrInvalid` is 422 `reason_too_long` / `reason_invalid_characters` on every route. |
| I-7 out-of-order lead events | `tasks.lead_owner` (migration `20261126100012`): per-lead watermark (holder, assigned-at). `MoveLeadWorkItemsHandler` advances it for every event and moves the previous holder's tasks to the lead's CURRENT holder by the watermark, so a stale event never moves a task backwards; a stale event is logged at WARN. |
| I-8 migration numbers | Fix-wave migrations are numbered `20261126100010` and above; `TestArch_UnreleasedMigrationsSitAboveTheReleasedHighWaterMark` refuses any file that is not listed in `internal/architecture/testdata/released_migrations.txt` and sits below the highest listed version (general: it no longer knows one hard-coded gap). |
| M-1 to M-5 | Non-adjacent duplicate ids count once; CRM leads are locked in id order (no 40P01); a lead that moved since a mode-2 selection is skipped as `lead_moved`; source equals target is 422 `same_assignee`; the stage-in filter is part of the list SQL. |
| M-6, M-7, M-13 | Lead assignment and call history are SQL keyset pages (`ListPageByLead`), a bad `page_size` is 400 `invalid_page_size`; the reports transfer takes an injected batch id factory; an all-scope caller's assignee check is `Directory.IsActiveMember`, one row, not a subtree walk. |

### Phase B, G5 Home summary (branch `feat/g5a-home-auth-2`)

`GET /home/summary` composes a Home from facts each module states about its own data (`internal/common/homefacts`, no module reads another's tables). The caller's lead scope over orders is resolved ONCE per request and every orders, invoice and payment fact is read inside it; the reminders are the caller's own (`assigned_to_membership_id`), approvals leave out the caller's own request, and the dispatch, stock and team stations are company-wide reads gated only by their app's read permission (those apps have no lead scope). A widget the caller may not see is absent. What customers owe is the `orders.receivables` projection (migration `20261126100016`), written in the transaction of the invoice, payment or credit note, so the Home never scans invoices. Widgets Go cannot compute honestly (sales goals and targets, discount and write-off approvals, route geo data, cheque deposits) are absent, listed in `docs/BFF_API_CHANGES.md` 4q.

### Phase B, G4 final review fix wave (branch `fix/g4-final-review`)

Status of the final review (`final-review-g4.md`): every Important and Minor finding is fixed; the two web reads and the two follow-ups of the web review are built. Migrations `20261126100014` and `20261126100015`.

| Finding | Decision |
|---|---|
| I-1 data race in the Orders scope tests | The shared fake lost its unasserted call counter; `go test -race -shuffle=on` of every package passes in a Linux container (the host has no C compiler). |
| I-2 history reads without a tenant predicate | `ListCallLogsPageByLead` and `ListAssignmentHistoryPageByLead` carry `tenant_id = $1 AND lead_id = $2`: the RLS policy is an OR with `is_platform()` and never becomes an index condition. EXPLAIN gates read the SHIPPED statement out of the sqlc file (`pgtest.ShippedStatement`) and plan it as the app role under RLS, custom and generic. |
| I-3 reminder finished between list and lock | The move skips a reminder that is terminal or no longer held by the previous assignee (like the Tasks twin); a bulk call never rolls back on it. |
| I-4 `?responsible=me` | Chosen: the **event subscriber**, not the bounded fallback. `MembershipCustodySubscriber` (CRM) consumes `identity.membership_deactivated.v1` and `membership_reactivated.v1` and writes the member's stand-in through `jobs.CustodyRefresher`, which converges on the directory's current truth (so a redelivered or reordered event is harmless). The read then needs no leaver list, no second scope walk, no per-leaver `EffectiveManager`: it is `query.ListPendingRemindersQuery{Mine}` reusing the scope the handler resolved once. Why not the DISTINCT query: it would keep an unbounded leaver list in the request path, a second place that knows custody, and a silent bound; the event makes the projection correct at the moment it matters. The hourly sweep stays as the repair for what no membership event announces (a manager's own change of manager). The window between a deactivation and the event being applied is seconds. |
| M-1, M-2, M-3, M-4 | One uuid parse (`pgconv.ParseUUID`), one `bulktransfer.Request`, one keyset skeleton (`pg.KeysetPage`) and one page-size parse (`pagination.ParsePageSize`, 400 on junk everywhere), and the dead unbounded `ListByLead` reads, `hierarchy.ActiveIDs` and the `LeadAccess` wrapper are deleted. |
| M-5 | The upward walk reports a cycle and a depth cap separately (`cycle_rows`, `capped_nodes`). |
| M-6 | Lead assignments carry a fencing token: `crm.crm_leads.assignment_version`, +1 per real assignment under the lead's row lock, on `crm.lead_assigned.v1`; `tasks.lead_owner` advances by it. No wall clock orders events any more. |
| M-7 | The custody write is `UPDATE ... WHERE id IN (SELECT ... ORDER BY due_at, id FOR UPDATE SKIP LOCKED)`: it never waits for, or deadlocks with, an assignment; the next sweep or event refreshes what it skipped. |
| M-8 | See F3: histograms and a Debug line; `Scope.MemberCount` replaces the copy. |
| M-9 | `GET /tenants/by-slug/{slug}` needs the reason and leaves the access row for a foreign company (`authn.EnterResolvedTenant`), as the id and header doors do. The existence of a slug is visible to an operator who holds `platform.tenants.view` anyway (they can list companies). **Superseded by X7 (2026-12-13):** the route and `authn.EnterResolvedTenant` are removed; `GET /tenants?slug=` and `GET /platform/tenants` return the same profile to a `platform.tenants.view` holder with no reason, because they are platform-wide reads. P3 and P4 still cover entering a company (header and path doors). |
| M-10 | `crm.reminder_assignment_history` is keyed to its reminder and its lead by same-company composite foreign keys. |
| M-11 | The migration-order guard is general: `internal/architecture/testdata/released_migrations.txt` lists every applied version; an unlisted file below the highest listed one fails. |
| M-12 | The row-lock tests wait for the second writer to appear in `pg_stat_activity` as lock-waiting (`pgtest.WaitUntilBlocked`) instead of a 750 ms window, and fail without the lock. Since 4476f4f0 the helper is `pgtest.RequireQueued`: the waiter must be blocked by the holder's own pid (`pg_blocking_pids`), and a writer that goes through while the holder is open fails at once; since 818f8129 that failure is `pgtest.ErrWriterProceeded`. |
| M-13 | The Tasks update drops the dead `state = loaded_state` predicate: the row lock is the one guard, and a zero-row update is an internal error, never a conflict. |
| M-14 | The Home read has its own statement (`ListMyPendingRemindersPage`): two plain equality arms, each on its own partial index, under a custom and a generic plan (EXPLAIN-gated). The general catch-all list stays, by a measured decision: each arm only narrows one company's pending set, and the gate pins that the tenant predicate alone keeps an index (never a Seq Scan across companies) under both plan modes. A lead's tasks likewise have their own statement. |
| Web reads | `GET /tasks/work-items?lead_id=` and `?open=true`, `GET /crm/leads/{id}/closed-reminders`, `GET /users/search?for=tasks`: see `BFF_API_CHANGES.md` 4o and `openapi.yaml`. They are reads, so ADR 0074's mutation answers do not apply to them. |

## Fitness function

`TestArch_NoCrossModuleImports` keeps the tree and the lead assignments behind the interfaces bound in `cmd/api` (a module reaches them only through `common/hierarchy` and `common/leadscope`). `TestArch_AuthorityWritesGoThroughTheAuthorityWriter` holds that the reports transfer writes only inside the authority writer, under the tenant lock. `TestArch_EveryRouteIsScopeClassified`, `TestArch_RouteHasSpecOperation` and `TestArch_BFFRouteGateTable` hold that each new route is scope-classified, in the OpenAPI spec and in the gate table. The rules themselves are held by the tests named in section 10: `leadscope_test.go`, `authorize_test.go`, `role_catalog_test.go`, `hierarchy_reader_integration_test.go` and the http suites `people_lifecycle_integration_test.go`, `platform_access_integration_test.go`, `crm/ports/http_listleads_test.go`, `orders_scope_integration_test.go`.
