# ADR 0075 — Which lead-linked records a caller sees: own, team or all, decided by permissions

**Status:** Accepted (owner ruling, 2026-11-26). **Amended by [ADR 0076](0076-org-hierarchy-visibility-and-the-people-lifecycle.md)** (2026-11-26): see "Amendments" below.
**Date:** 2026-11-26

## Amendments (ADR 0076)

* **The team walk includes inactive members and passes through them** (decision 1 and the Tasks hierarchy bridge): a leaver's records stay visible to the managers above them (H4, closes N-3). The walk is cycle-guarded and capped at 64 levels (H9, closes N-2). Both are one reader, `internal/common/hierarchy`.
* **A write follows the read scope** (decision 4's sentence "Writes themselves are not narrowed by scope" is withdrawn, W1, closes N-1): a write on a record outside the caller's scope answers 404 exactly as an unknown record, and the command does not run. **Built for Orders and Dispatch in Phase B (G4c).**
* **Seeded defaults** (decision 6) are replaced by ADR 0076 section 3: Sales Manager and Senior Manager hold the team tier, not `read_all` (V4, closes N-6); Team Lead gains `crm.leads.assign`; the accounts roles are new.
* **Reminders follow the lead's scope**, not the reminder's assignee (V6); consignment notes follow their order's scope (closes N-9; built in G4c). Reminders: Phase B (G4b).
* **The resolver** takes `leadscope.Perms{ReadAll, ReadTeam, ReadUnassigned}` and adds `SeesUnassigned` and `MayAssignTo`.

## Context

Review of G1 found that the new order and quotation lists showed every order of the company to every holder of `orders.*.read`, while CRM already narrows leads to the member they are assigned to. An order carries a `customer_lead_id`, so a sales executive who cannot see lead X in CRM could list every order and quotation of lead X.

The owner's ruling, verbatim: *"Own lead, team lead can see his team's orders, dispatch team, admin and owner can see all. So keep it permissions and roles based. Role and permission combination decides what is visible to whom."*

## Decision

1. **Three scopes, chosen by permissions on the caller's roles, never by a role name:**
   * **own** (no scope permission): the records on leads assigned to the caller.
   * **team**: `orders.orders.read_team` / `orders.quotations.read_team`: the caller's own plus those of everyone under them in the reporting hierarchy (`identity.tenant_memberships.reports_to`, the relation `PUT /users/{id}/manager` maintains; active members, transitively).
   * **all**: `orders.orders.read_all` / `orders.quotations.read_all`, or operator reach, or `tenant.admin` (which implies every non-reserved permission of its own tenant): the whole company.
   The permissions widen what `*.read` shows; none of them grants view on its own.
2. **One resolver.** `internal/common/leadscope` holds the rule (`Resolve`, `Scope`, `LeadFilter`, `CanSeeLead`). `authn.ResolveLeadScope` turns a caller's permissions into the two booleans it needs. CRM's `assigneeScope` (read_all or own) now goes through the same code. Any later lead-linked module uses it, with its own `read_all` / `read_team` names.
3. **The zero `Scope` sees nothing**, so a scope that was never resolved cannot leak.
4. **Applied everywhere the record is read:** the order and quotation lists (and so the `customer_lead_id` filter), the order and quotation detail `GET`, **the order's sub-resources** (the payments list and the invoice `GET`, which follow the order: the same resolver and the same lead check, no second mechanism), and the answer of a write (a write whose result the caller may not see answers 204, ADR 0074; for the sub-resource writes, record payment, credit note and invoice the order, that means an order outside the scope). A record outside the scope is `404`, exactly as a record that does not exist; an unknown order and an out-of-scope order are the same `order_not_found`. There are no counts on these lists to narrow. ~~Writes themselves are not narrowed by scope (only their answer is).~~ **Withdrawn by ADR 0076 W1 (built in G4c):** every orders and quotations write resolves the caller's scope first, a record outside it answers 404 `order_not_found` / `quotation_not_found` as an unknown record, and the command never runs (the credit note's invoice lookup uses the caller's scope, not `leadscope.All()`). A new quotation needs its lead in the caller's quotation scope (404 `lead_not_found`, W3).
   **CRM leads have the team tier** (`crm.leads.read_team`): CRM's `assigneeScope` is `ResolveLeadScope(team, crm.leads.read_all, crm.leads.read_team)`, so the lead lists (and the `?assignee=` probe: a member outside the scope is 403), the lead detail and every lead sub-route (404 outside it), and the reminders (list and actions, by their assignee) follow the same three tiers.
5. **The data comes in through two interfaces bound in `cmd/api`** (a module may not read another's schema; the Tasks hierarchy bridge is the precedent): the hierarchy walk (Identity) and the lead assignee (CRM, `crm.crm_leads.assignee_membership_id`). The list filters by `customer_lead_id = ANY(lead ids visible to the scope)`; the detail asks the lead's assignee. A scope that sees no lead answers an empty page without reading.
6. **Seeded defaults:** Sales Executive none (own); Team Lead `orders.quotations.read`, `orders.orders.read` and both `read_team`; Sales Manager and Senior Manager both `read_all`; Dispatch Manager `orders.orders.read_all`; Dispatch Executive `orders.orders.read` and `read_all` (the dispatch team ships every order); CRM leads: Team Lead `crm.leads.read_team` (on top of `crm.leads.read` and `manage`), Sales Manager and Senior Manager keep `crm.leads.read_all`, Sales Executive keeps own, the dispatch and purchase roles hold no CRM lead permission; Company Owner and the administrators through `tenant.admin`. Company-created roles get the permissions their creator names.

## Fitness function

`TestArch_NoCrossModuleImports` keeps the data on the other side of the two interfaces (a module reaches CRM's assignments and Identity's hierarchy only through `common/leadscope`, bound in `cmd/api`). The rule itself is held by `internal/common/leadscope` (unit), `authn.ResolveLeadScope` (unit), the Orders list and detail handlers (unit), the adapter filter (integration) and `cmd/api/orders_scope_integration_test.go` (own, team, all; 404 out of scope; permission-driven, not role-name-driven; the sub-resources and their 204 answers) and `crm/app/query/leads_test.go` with `crm/ports/http_listleads_test.go` (the CRM tiers).

## Consequences

* The lead assignment is read synchronously from CRM's table at the composition root; there is no replica to lag. The cost is a lead-id list per scoped list request, bounded by the leads of one member or one team.
* A lead that is reassigned moves its orders' visibility with it immediately.
* A role that holds `orders.orders.read` without any scope permission now sees only the orders on its own leads. A role that should see everything must be given `read_all`.
* The CRM team tier (`crm.leads.read_team`, added in the G3 follow-up) uses the same hierarchy bridge as Orders; a CRM list narrows by `assignee_membership_id = ANY(members)`.
