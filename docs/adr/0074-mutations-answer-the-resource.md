# ADR 0074 — A successful write answers the resource, exactly as the GET answers this caller, and never fails after it committed

**Status:** Accepted (review of G1 + G2, fix wave of 2026-11-26).
**Date:** 2026-11-26
**Amends:** nothing; it records a rule that was cited without a Go ADR. [ADR 0038](0038-pagination-strategy.md) is the pagination ADR; the "answer the updated resource" rule the web calls its rule 11 was a web decision that the Go code cited as "ADR 0038 web contract". That citation is retired: this ADR is the Go record of the rule.

## Context

The web (a BFF in front of this API) treats the response of a write as the new state of the resource and must not follow it with a second read. Until G2 every write answered `204` with no body, so the web refetched after every action. G2 changed about fifty routes to answer the updated resource. The review of G2 found four gaps the first cut left open:

1. A caller who may **write** a resource but not **read** it received the full DTO: a grant the permission model never gave (a user's email, names and reporting line to a holder of `identity.users.deactivate` without `identity.users.view`).
2. The answer is read **after** the command's transaction committed. A read that failed answered 500 or 404 for a write that had succeeded, so the client retried; a non-2xx is not stored by the idempotency middleware, so the retry ran the command again (a second token payment, a second deactivate).
3. Each module copied the read of its own `GET` into its write helper. The copies already diverged (a not-found mapped to 404 in one and to 500 in the other).
4. The `role_id` alias kept on the create-role answer for "older clients" contradicts the pre-launch rule: nothing is live, so there are no compatibility shims.

## Decision

### 1. The answer is the GET's, to a caller the GET would serve

A successful write answers **200** (a create: **201**) with the resource **exactly as `GET` would answer this caller**: the GET's own query, projection, scoping and field gates, and only when the caller satisfies the GET route's own gate (its permission, the "own record or permission" rule for users, the permission in the path tenant for tenants, the assignee or lead scope for CRM leads and for orders and quotations, ADR 0075).

A caller who may write but not read gets **204 No Content** (a create: **201** with `{ "id": "..." }`). The write has happened; the caller is told nothing they could not already read. The web keeps one rule for both shapes: "no body, refetch if you can".

### 2. A committed write never answers an error

After a command returned success, a failed follow-up read is logged at ERROR and the answer is **204** (a create: 201 with `{ "id" }`). The one exception is not a failure: a read that the GET's own visibility rule hides from the caller (a permission request the decider cannot see) is the same 204, logged at INFO.

### 3. One loader per resource, one helper for the rule

* Each module has one `readXDto(ctx, ...)` that the `GET` handler and every write of the resource call, so the two cannot drift. It returns the module's not-found error as it is; the GET maps it to 404, the write helper treats it as "hidden".
* The rule exists once, in `internal/common/httpanswer.Answer`. A module's write helper gives it the command's error, the error mapper, the GET's gate (`MayRead`), the loader and its JSON writer. It is tested once (table-driven: 200 equals the read, no read gate gives 204, a failed read gives 204, a refused command is mapped and never reads), and each module tests its own gate and loader (the body equals the GET's bytes; a writer without read gets 204 and the write committed).
* **The handler runs the query.** A command handler returns only an `error` (or a create's new id); the port composes the answer by calling the GET's query. A command does not return a read model. (`SavePreferences` followed this rule in this wave; `companysettings` returns results and is the one older exception.)

### 4. The routes that stay 204, and why

* `POST /auth/logout`, `/auth/change-password`, `/auth/request-password-reset`, `/auth/reset-password`, `/auth/request-email-change`, `/auth/confirm-email-change`, `DELETE /auth/sessions` and `/auth/sessions/{familyId}`: there is no resource to answer (a session ends; a password is never returned).
* `DELETE /platform/impersonation/sessions/{sessionId}`: the resource is gone after the action. (`POST /platform/unverified-contacts/{id}/reject` and `/verify` left this list in the marketplace wave: a rejected or verified contact is still readable, so both answer `200` with the contact.)
* `POST /crm/reminders/{id}/sent|cancel`, `POST /notifications/{id}/read|dismiss`, `POST /notifications/read-all`: no single-resource read exists for them (reminders and notifications are read as lists).
* Creates that answer their own envelope (`POST /crm/leads/{id}/calls`, `/reminders`, `POST /tasks/work-items`, `POST /orders/quotations`, `/payments`, `/credit-notes`, `POST /inventory/products`, `/batches`, `/movements`, `POST /dispatch/consignment-notes`, `POST /permission-requests`): they return the new id and facts the create alone knows (an `already_existed` flag, warnings), not the resource. `POST /orders/quotations/{id}/approve` answers the new order's id.
* Bulk calls that answer their own envelope (ADR 0076): `POST /users/{userId}/reports/transfer` returns who moved and who was skipped with a code (`{ moved, skipped }`); the lead and task bulk transfers of Phase B answer `{ batch_id, assigned, skipped, remaining }`. There is no single resource to read back.
* `POST /platform/unverified-contacts/bulk` answers the bulk import envelope of every kind (per-row verdicts), and `POST /platform/contact-uploads/{id}/approvals` answers `200` with the upload as its `GET` reads it.
* `POST /marketplace/checkouts` answers `200 { lines }` (a result for every lead of the cart: `requested` with its `purchase_id`, or why not): the cart is no resource, each line is its own purchase request and one line's refusal never undoes another.

### 5. Idempotency replay

A command sent with `X-Command-Id` is stored with its answer, whatever that answer is, and a retry replays it with `X-Idempotent-Replay: true`. Now that the answer of most commands is the resource, the replay is the resource body (or the 204 of a caller without read), never a second execution. A failed read after the commit is a 204 and is stored, so it is replayed, not re-run.

### 6. No aliases

The create-role answer is the `RoleDto` (`id`). The `role_id` field is removed; the web's create-role schema reads `id`.

## Consequences

* The web must not branch per route on "204 or 200": it reads the status once, as above.
* Every new write route answers through `httpanswer.Answer` with its module's loader; a route that answers its own body must be listed in section 4.
* The cost is one extra read per write, inside the request, which the web used to make as a second request.

## Fitness function

**Fitness function:** convention-only — not mechanically expressible. "A handler answers a write through `httpanswer.Answer`" cannot be asserted from the call graph without banning legitimate `writeJSON` use; the rule is held by the table-driven test of the helper (`internal/common/httpanswer`), one gate-and-loader test per module (`write_answer_test.go` in the CRM, Dispatch, Tasks and Orders ports; the `mutation_dto_*_http_test.go` and `mutation_view_gate_integration_test.go` suites for Identity, Orders, Tasks and Inventory), and by review of each new write route against section 4.

## Alternatives considered

* **A minimal body for a writer who cannot read** (`{ "id", "updated_at" }`): rejected. The web's Zod schemas stay single-shape (DTO or no body), and the web already has the "refetch if you can" path.
* **An error for a failed read after a commit:** rejected, see the context: it invites a retry of a write that succeeded.
* **Keeping 204 everywhere and refetching:** rejected by the web (two round trips per action, a flash of old state).
