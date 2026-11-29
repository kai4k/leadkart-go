# ADR 0077 — A deactivation hands the leaver's work on

**Status:** Accepted (owner, 2026-11-29)
**Date:** 2026-11-29

Amends ADR 0076 (L2 "deactivation rewrites nothing", L8 "never automatic", and the rejected row "move a leaver's leads to their manager automatically"). L1 (deactivation is never blocked), L3 (attribution) and L9 (a rehire gets nothing back) stand.

## Context

Moving a leaver's work was manual and afterwards: bulk-assign leads, bulk-reassign tasks, transfer reports. Three skippable steps, three permissions, and a request the leaver raised stayed Pending for ever. The owner ruled: cancel their pending permission requests, and assign their work to the team lead or auto-assign to someone else.

## Decision

The deactivation carries a handover plan (approach C of the design): identity's part commits with the deactivation, CRM and Tasks run theirs from the outbox.

- `POST /users/{id}/deactivate` takes `handover { work { to: manager|member|auto, membership_id }, reports_to_membership_id }`; absent means the team lead (the nearest active manager above the leaver, else an active Company Owner).
- In the deactivation's transaction, under the authority lock: the status change; the leaver's Pending permission requests are cancelled with cause `requester_left`; their direct reports are re-parented by the TransferReports rules (a report that cannot move is skipped and stays); the plan is written to `identity.member_handovers`. Only the plan's own input is refused (422 `assignee_not_eligible`, `manager_not_eligible`), before any write.
- The plan rides `identity.membership_deactivated.v1` (an optional `handover` field). CRM moves every lead (every stage; reminders follow their lead) and Tasks every open task, then each emits a result (`crm.leads_handed_over.v1`, `tasks.work_items_handed_over.v1`); identity stores the results in `identity.member_handover_results` and reads them back as `UserDto.handover`.
- Auto picks, per kind, the lightest-loaded candidate: the leaver's active teammates (the team lead's other direct reports) who hold the permission to work that kind. Identity resolves the candidates and puts their ids on the event; the module that owns the records measures the load. The whole book goes to one person (a PCD book is a territory).
- If the receiver cannot take the work when the job runs (it left in between), the chain is the team lead, then leaving the records in today's queue under the team lead's custody. The handover reads `needs_owner` and the web offers the manual tools.
- A job is replay-safe: a bulk call moves only what the leaver still holds, and a result row is written once per kind.
- History stays attributed: every move writes the module's own history rows, `assigned_by` the admin who deactivated, reason "Left the company: ...". When platform staff deactivate (an operator in a foreign company, an impersonation session), the row names the operator's person in `act_operator_id` and no member (`assigned_by` is then NULL, exactly one by CHECK); the company-facing reads say `by_support` and never name the operator. The stamp is never the leaver.

## Consequences

- The three manual steps remain for what is left (`needs_owner`) and for a rehire's territory, but are no longer the way to do a normal leave.
- Quotations, orders, payments and consignment notes follow their lead and need no move. A request waiting on the leaver is already with the next manager up.
- "The book X left" stays selectable: a lead filter and a bulk mode by handover id (index on `assignment_history(tenant_id, batch_id)`) hand a replacement hire the territory in one call. When the CRM and Tasks have both reported, identity emits `identity.member_handover_completed.v1` and Notifications sends the digests (admin, team lead, each moved report, the new approver), one notice each. The member list flags a leaver whose work still waits for an owner.
- Shelved by the owner (2026-11-29): field work; the area-owner routing of a leaver's leads is not built, the preferred-assignee port stays a no-op default.

## Fitness function

`TestArch_AuthorityWritesGoThroughTheAuthorityWriter` holds that the plan's writes (the status change, the request cancellations, the reports' move) happen inside the authority writer's lock. `TestArch_RouteHasSpecOperation` and `TestArch_BFFRouteGateTable` hold the new route in the spec and the gate table. The behaviour is held by `handover_test.go` (identity), the two `member_handover_test.go` files (CRM, Tasks), `member_handover_pg_integration_test.go` and `cmd/api/leaver_handover_e2e_test.go`.
