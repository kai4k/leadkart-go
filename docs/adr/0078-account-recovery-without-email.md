# ADR 0078 — Account recovery without email: an admin resets a password, an approved request or an admin changes the sign-in email

**Status:** Accepted (owner, 2026-12-03)
**Date:** 2026-12-03

Supersedes the email flows of ADR 0057 (the emailed password-reset link and the emailed email-change confirmation) and ADR 0069 pending item 51. ADR 0053 (must-change-password, lockout), ADR 0068 (sessions, Argon2id gate) and ADR 0069 (rank, act-downward) stand.

## Context

LeadKart sends no email: no mail provider is configured and the owner does not want one at launch. The emailed flows (`POST /auth/request-password-reset`, `/auth/reset-password`, `/auth/request-email-change`, `/auth/confirm-email-change`) therefore could not work, and they were the only anonymous credential surface besides login and refresh. A pharma PCD company is small and managed: every member has an admin who already creates them, deactivates them and sets their roles.

Owner decisions (design `account-recovery-design.md`, owner-approved 2026-12-03; 2026-11-29 backlog):

1. A member asks for an email change (new address and a reason); their admin decides it. On approval the email changes, every session ends and the requester is told in the app.
2. The owner's own change (and anyone the company cannot decide) is decided by LeadKart staff.
3. An admin may change a member's email directly (audited).
4. Forgot password = the admin resets it: a temporary password shown once, the person must change it, every session ends.
5. The email-link flows are removed.

## Decision

**Who may act (`authority.Actor.MayManageCredentialsIn`, then `MayManageCredentials`).** A person's credentials are global (one email, one password across companies), so changing them is an Administrator-tier act (security review ACR-C1, controller ruling 2026-12-04). An admin may reset or re-address a member, or decide their request, when the caller: is a valid member of the SAME company, is of the Administrator tier (the Company Owner or an Administrator-tier role; a Manager-tier holder of the permission is refused `admin_tier_required`), holds `identity.users.update`, is not the target, and strictly outranks the target (ADR 0069). Never an impersonation session (`impersonation_not_allowed`), never under a foreign `X-Tenant-Id` (`tenant_scope_not_supported`: staff use the platform routes). The caller's authority (`MayManageCredentialsIn`, which needs no target) is decided before the target is looked up, an attempt is spent or a password is hashed, so a caller with no authority learns nothing about the target and spends nothing; the full rule is decided again under the authority lock. LeadKart staff decide instead when the target is a company owner or a super-admin member (`staff_authority_required`), or the person is ACTIVE in another company too (`not_allowed_cross_company`; one active membership per person is a database rule, so this is defence in depth): their sign-in is not one company's to change. An inactive membership elsewhere does not count (ACR-I2). The target must be an active member (`user_inactive`). Staff (`platform.users.manage`, `MayManageCredentialsAsStaff`) may act on anyone but themselves; another staff member's sign-in is a super user's only.

**Admin password reset.** `POST /users/{userId}/password-resets` (staff: `POST /platform/persons/{personId}/password-resets`) answers `201 {temporary_password, must_change_password: true}` with `Cache-Control: no-store`, once. The password is random (at least 16 characters and at least the company's minimum length; staff: the longest minimum of the person's active companies), one of each class, from alphabets without look-alike or chat-markup characters (about 88 bits at 16 characters); it skips the breached-password list. It expires after `Identity.TemporaryPasswordTTL` (24 hours by default, at most 7 days; ADR 0069 item 64): the sign-in with an expired one answers `403 temporary_password_expired` after the password is verified, and an admin resets again (ACR-C2). Deactivating the member voids a pending temporary password, and so does adding the person to another company (a membership created for an existing person never revives another company's temporary password). The reset clears the person's login lockout (ACR-I3). It is hashed under the Argon2id gate (`503 service_busy` when saturated), never logged, never stored in clear, and never replayed: `X-Command-Id` is ignored on these routes (the idempotency keyer marks them ineligible), so the answer never enters the idempotency table. In one transaction, under the company's authority lock and the person-change guard: the hash is replaced, `must_change_password` set, the security stamp rotated and every refresh family of the person revoked (`password_reset`). Limited per ACTING person (`RateLimit.AdminPasswordReset`, 1 every 5 minutes, burst 5; ADR 0069 item 64). Audit: `identity.person_password_reset_by_admin.v1` (who reset whose) beside `identity.person_password_changed.v1`.

**Admin email edit.** `PUT /users/{userId}/email {email}` (staff: `PUT /platform/persons/{personId}/email`) answers the user (or person) as its GET (ADR 0074). The address must be free (`409 email_taken`) and new (`422 email_same`). Limited per acting person (`RateLimit.EmailChange`, 1 a minute, burst 5), like the requests, so `email_taken` is never an unlimited oracle (ACR-I1). The stamp rotates, every family is revoked (`email_changed`), the person's pending request is cancelled (`email_changed`), and `identity.person_email_changed.v1` names the inbox to tell.

**Email-change requests.** A new aggregate, `emailchange.Request` (table `identity.email_change_requests`, RLS by company, never deleted): requester membership, person, current and new email, reason (1 to 500 characters, the human-text rule), the approver fixed at creation (`company`, or `platform` for an owner or a super-admin member; staff may decide any request, so one whose company has nobody left to decide it is not stuck), state `pending → approved | denied | cancelled` with the decider (a decided row names exactly one: a company member or a staff person, never the requester: CHECKs), the decision time and reason (set exactly when denied: CHECK), and a cancel cause (`withdrawn`, `superseded`, `requester_left`, `email_changed`). One pending request per person whatever the company (partial unique index); a new request in the same company supersedes the pending one, one in another company is `409 email_change_pending`. Routes: `POST/GET /email-change-requests` (`?role=requester|approver`), `GET /email-change-requests/{id}`, `POST .../{id}/approve|deny|cancel`; staff: `GET /platform/email-change-requests`, `POST .../{id}/approve|deny`. A request is created only after the whole request is validated, then the address looked up, per acting person under `RateLimit.EmailChange`. The company decision answers a caller who may not decide the request `404` whatever its state (as the permission requests), then runs the same policy under the authority lock through the person-change guard. One lock order for every credential change (ACR-M5): tenant lock, membership, person row, request row; a staff decision takes the person row, then the request row, in one platform transaction. Approving re-checks the address and changes the email in the same transaction as the decision. A leaver's pending request is cancelled in the deactivation's transaction (`requester_left`). Events: `identity.email_change_requested.v1`, `..._approved.v1`, `..._denied.v1`, `..._cancelled.v1` (tenant-scoped, in the outbox, which is the audit log).

**Telling the member.** No email: the Notifications module writes an inbox notice, category `email_change` (migration `20261203020003`), target kind `account`, on `identity.person_email_changed.v1` (to the inbox the event names: the requester, or the edited member) and on `identity.email_change_request_denied.v1` (with the reason).

**Telling the deciders (ACR-I4).** A new request (`identity.email_change_requested.v1`, which carries the requester's rank) tells its deciders, category `approval_requested`: a company request the company's Administrator-tier holders of `identity.users.update` (or `tenant.admin`) who outrank the requester (target `email_change_request`), a platform request the staff holding `platform.users.manage` (target `staff_email_change_request`); at most 20. The Home approvals card counts the company requests the caller may decide (kind `email_change`), and the operator's platform stats count the requests waiting for staff (`email_change_requests_pending`).

**Removed.** The four email-link routes, their commands, DTOs and error codes, the person columns of the pending reset and the pending email change (migration `20261203020001`, pre-launch, no data kept), the reset and confirm rate limits, and the worker's email dispatch subscriber. The `common/email` port (`email.Gateway`) stays, with no caller, for a future flow.

## Consequences

- There is no anonymous password route: login and refresh are the only anonymous credential routes, and the edge launch gate (production checklist L1) shrinks accordingly.
- A member who forgot their password needs their admin; an owner needs LeadKart support. The temporary password is handed over out of band by the admin; whoever reads it can sign in once and must change it.
- A person with an inactive membership elsewhere is their current company's to recover (the design's rule); only an ACTIVE membership elsewhere makes them staff's.
- The company decision and the single read answer `404` to a member who may not decide a request, whatever its state, so a request id tells a non-decider nothing.
- A temporary password nobody used within 24 hours is dead; the admin resets again. A person who rejoins a company with only an expired temporary password needs a reset.
- Only the Administrator tier recovers members: a Manager-tier HR role with `identity.users.update` edits profiles but cannot change a sign-in.

## Alternatives considered

- **Keep the emailed links and add a provider.** Rejected by the owner for launch: no mail infrastructure, and a managed company has an admin anyway.
- **Let the admin type the new password.** Rejected: the admin would choose and know a password the person might keep; a random one-time password with a forced change is the Okta and Google Workspace admin-reset shape.
- **Security questions or SMS codes.** Rejected: weak (questions) or a new provider (SMS).

## Sources

- NIST SP 800-63B §6.1.2.3 (replacement of a lost authenticator), §5.1.1.2 (memorized secrets).
- Okta "Reset a user's password" (admin console, temporary password, force change); Google Workspace "Reset a user's password".
- OWASP Forgot Password Cheat Sheet (no account enumeration; session invalidation on reset).

## Fitness function

- `TestArch_ImpersonationToken_RefusedExactlyWhereTheListSays` (every write route refused to a session), `TestArch_MutatingRoutesRequireAuthorization` (self-service routes listed with reasons), `TestArch_RouteHasSpecOperation`, `TestArch_PasswordFieldsTyped` (the one allowed response type), `TestIdempotencyCallerKeyer_PasswordResetsAreIneligible`.
- `TestE2E_AccountRecovery_*` (cmd/api, the authorization matrix of the security review), the credentials command tests (`TestAdminResetPassword_Refusals` pins the Manager-tier refusal), `TestLogin_TemporaryPassword_RefusedAfterItsLifetime`, the repository round trip and plan gates (`TestEmailChangeRequestLists_UseTheirIndexes`).
