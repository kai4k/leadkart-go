# ADR 0079 — Account states (Active, Inactive, Left) and multi-company sessions

**Status:** Accepted (owner, 2026-12-07)
**Date:** 2026-12-07

Amends ADR 0076 (L1: "inactive" meant "left"), ADR 0077 (a deactivation is now "mark as left"), ADR 0078 (RR-C1: the credential rule on join and return, for a person active in another company) and ADR 0069 (c) (one active account at a time: a person may now be Active in several companies, and `email_has_active_membership` and `person_active_elsewhere` are gone). Everything else in those ADRs stands.

## Context

Bulk import (design `2026-12-07-bulk-import-design.md`, owner decisions 2026-12-07) creates a company's team in one pass. Imported people must exist, own leads and hold reporting lines before anyone can sign in, and the company activates them later, one by one or all at once. Today a membership is Active or Inactive, and Inactive means "left the company": the hand-over of leads, tasks and reminders runs and the member drops out of every team, picker and hierarchy. There is no state for "still with the company, cannot sign in". A person also may hold at most one Active membership (`uq_memberships_person_active`), so a consultant or a group's staff who work for two companies cannot be active in both.

Owner decisions:

1. Three states: **Active**, **Inactive** (switched off, still with the company, no hand-over), **Left** (ex-employee; the hand-over runs). Global suspension by staff stays as it is.
2. Inactive members are still with the company: an Inactive member may be a reporting manager and may own leads; only Left members are excluded.
3. One person, one login, active in several companies at once; after sign-in a person active in more than one company picks the company and can switch. The one-device rule stays per person.
4. Activation issues temporary passwords, shown once; everyone changes theirs at first sign-in. A person who already has a LeadKart login in use elsewhere keeps it.

## Decision

**States and transitions (`membership.Status`, wire `active | inactive | left`).** Four transitions on the aggregate, each idempotent on its own target state:

| Transition | From → to | Event | Notes |
| --- | --- | --- | --- |
| `SwitchOff(reason)` | Active → Inactive | `SwitchedOffEvent` / `identity.membership_switched_off.v1` | reason required; Left refused (`ErrLeft`) |
| `Activate(reason)` | Inactive → Active | `ActivatedEvent` / `identity.membership_activated.v1` | reason optional; Left refused (`ErrLeft`) |
| `MarkLeft(reason, plan)` | Active or Inactive → Left | `LeftEvent` / `identity.membership_left.v1` | reason required; sets `left_at`; carries the hand-over plan (ADR 0077) |
| `Reactivate()` | Left → Active | `ReactivatedEvent` / `identity.membership_reactivated.v1` | clears `left_at`; Inactive refused (`ErrNotLeft`: activate instead) |

One reason rule serves the three reason-taking transitions: trimmed, at most `membership.ReasonMaxChars` (500) characters, no control or direction-override characters. `identity.membership_deactivated.v1` is renamed `identity.membership_left.v1` with the same fields (pre-launch: no alias). "Current" (`Status.IsCurrent`) means Active or Inactive: still with the company.

**What each state keeps.** Inactive keeps everything: manager links, reports, owned leads, open tasks and reminders. It only cannot sign in. Left hands the work over (ADR 0077) and drops out of the hierarchy, as "inactive" did before.

**Who may receive work.** A receiver the system picks by itself (the team lead of a hand-over, auto hand-over candidates, notification recipients, reminder custody) is Active only: an Inactive member would hold work nobody acts on. A target a person names (a lead owner, a task assignee, a reporting manager) may be Active or Inactive and never Left, so team, leads and activation can happen in any order.

**Several companies at once.** The one-Active-membership-per-person index is dropped. Sign-in that finds more than one Active membership answers a short-lived signed company-choice token (its own audience, never a Bearer access token) and the list of companies; choosing one opens the session in that company. A signed-in person switches with `POST /auth/company-switches`, which mints a new refresh family for another Active membership of the same person; a Left or Inactive membership, or one of another person, is refused (`not_yours`), and the company the session is already in is refused before any budget is spent (`already_current`). The switch opens its session through the same opener as the choice: under the person row lock it requires that the access token's session is still the person's current one and the stamp unchanged (else `401 stale_token` with the Bearer challenge, as authn's; a session that ended before the call is already `401 session_replaced` at the sign-in check), ends every other session (reason `company_switched`, whose refresh answers `session_replaced` like a sign-in elsewhere: another session replaced it) and spends the person's `company_choice` budget on top of the global limiter, which keys a signed-in request by member. The new session keeps the device label of the one switched from: a switch is the same device. It is refused to an impersonation session (both refused-route lists, `authn` and its arch restatement, name it). The capabilities answer `companies`, the person's sign-in-able companies read fresh (`[]` when impersonating), so the web lists the switch targets without a second call. The BFF keeps owning cookies. The one-device rule stays per person.

**A choice token is used once, sign-out included.** The token carries `opened`, the number of refresh families the person has ever opened, read under the person row lock that every family insert holds. Families are never deleted (`TestArch_RefreshFamilies_AreNeverDeleted` fails on a delete method or a `DELETE` / `TRUNCATE` of the table), so the count only grows: any session opened after the token was issued (its own choice, another sign-in, a switch) makes it stale whatever sign-out followed. Carrying the current session id instead let a token replay after a sign-out (the person had no current session again: A-B-A); a timestamp would depend on the clock.

**Credentials on activation, join and return (amends ADR 0078 RR-C1).** `person_existed` means "the person is Active in another company". Only then is the person's credential kept on activation, on joining a company, and on reactivation: resetting it would lock them out of the company where they work. A person Active nowhere, a returning leaver and an imported person included, gets a new temporary password on activation, as ADR 0078 does for add-member; the rest of RR-C1 (replacement in the membership's transaction, forced change, lifetime, audit) holds. Adding a member (`POST /users`) and registering a company with an existing owner join a person Active elsewhere with the login they have (the typed password is not set, `person_existed: true`), and reactivating a leaver Active elsewhere issues no password. The one-Active refusals (`email_has_active_membership`, `person_active_elsewhere`) are gone. `person_existed` is decided on `lockReturning`'s in-transaction read, so a membership that changes between a check and the transaction cannot decide it.

**Sessions of a person in several companies (pre-flight F1).** Switch-off and mark-as-left revoke only that company's refresh families (`membership_switched_off`, `membership_left`). A pending email change belongs to the company it was asked in: every departure cancels the person's request in that company (`requester_left`), whatever else they hold, since that company's admins can no longer decide it once the person may sign in elsewhere (`not_allowed_cross_company`) and the requester has no session there to withdraw it; a request asked in another company stays (fix round 1 of the T4-6 review, I1). The temporary password is person-wide: it ends only when the person is Active in no other company (an Inactive membership elsewhere does not keep it: it cannot sign in, and its activation issues a fresh temporary password, so the credential protects nothing there). The departure reads the person's Active memberships on its own transaction, under the person row lock, through the one in-transaction reader every return to a company uses (`lockReturning`). The security-stamp rotation the transition causes is person-wide, so a session of the same person in company B needs one refresh (the BFF refreshes once and recovers), and an open company-choice token expires.

**Deviations from the design (pre-flight F8).** Bulk activation answers at most 50 members per call (Argon2id hashing bounds it); the caller loops on `remaining`. The bulk-import request gains `last_chunk` and `file_name` (Plan 2).

## Addendum: owner decisions 2026-12-08 (Plan 1 final fix wave)

These amend the Decision above where they differ; ADR 0078 carries the credential rule's side.

1. **Adding a person still current elsewhere is never blocked.** Company X may add, activate or reactivate a person who is Active or Inactive in company Y; marking them Left is Y's job. No refusal was added on activation or reactivation (this replaces the review's C1(b) proposal).
2. **A shared login is only the person's or LeadKart staff's to change.** "Elsewhere" is one predicate, `membership.CurrentElsewhere` (a membership in another company that is Active OR Inactive, never Left), read by every guard of a credential, email or stamp change: the credential rule (`staffScope.decide`, `admitOneCompany`), the join and return path (`lockReturning` → `keepsSharedLogin`), activation, reactivation, add-member, registration and the import's `person_existed` warning (review M9). `person_existed` now means "the person holds a login and is current in another company": the join, activation and reactivation keep that login and issue no password. A person with no credential yet (imported, never activated) gets the first temporary password from whichever company activates them first. The departure's choice whether the temporary password survives stays Active-only (`membership.ActiveElsewhere`): an Inactive membership cannot sign in with it.
3. **A LeadKart staff email is never attached by a company.** Add member (`POST /users`), registration (`POST /tenants`) and an import row refuse an address of a current member of the platform tenant: `409 staff_email` (import: `errors.email: [staff_email]`, dry run included). LeadKart's own tenant adds its staff as ever. An email change to any used address is already `409 email_taken`, a staff address included. The refusal says only that the address is staff's, and only to a caller who may add members (rate-limited, `create_user`).
4. **The old company is told of every sign-in elsewhere.** Every session start (a password sign-in, the company choice, a switch) names its company (`person.SessionCompany`; `identity.person_session_started.v1` gains `tenant_id` and `membership_id`). Notifications (`SignedInElsewhereSubscriber`, bound to Identity reads in `cmd/internal/bridges.SignedInElsewhere`) tells every other company where the person is Active or Inactive: its members holding `identity.users.deactivate` or `tenant.admin`, and the person's Active manager there, never the person, at most 20 a company. Copy: "<Name> signed in to another company. If they have left, mark them as left." Category `member_signed_in_elsewhere` (migration `20261208000001`), target kind `team_member` whose `id` is the member's membership id, which the web opens as page state in Team, never in a URL. Ruling: the notice does not name the company signed in to (cross-company privacy; cheap to change). It is replay-safe (a sign-in does not un-happen) and deduplicated per membership and session.
5. **Rate limits: normal use never meets a 429; a budget bites only brute force or a sweep.**

| Limit | Was | Now | Why |
| --- | --- | --- | --- |
| General, signed-in (per member) | 10/s, burst 60 (shared with anonymous) | 50/s, burst 200 (`MemberRateLimit`) | A Team page load is about a dozen calls, "Activate all" walks every page; the live suite needed pauses at 60. |
| Signed-in ceiling (per client address) | 10 × the address limit | 10 × the member limit | Keeps one address holding many member tokens finite. |
| General, anonymous (per address) | 10/s, burst 60 | unchanged | Bites only floods. |
| `login` (per person) | 6/min, burst 12 | unchanged | The lockout (423) comes first; brute force only. |
| `refresh` (per session) | 30/min, burst 20 | unchanged | Once per 10-minute token; every tab waking at once fits. |
| `tenant_registration` (per address) | 10/min, burst 5 | unchanged | Anonymous. |
| `change_password` (per person) | 5/min, burst 5 | unchanged | Done once. |
| `admin_password_reset` (per acting person) | 0.2/min, burst 5 | 2/min, burst 20 | A go-live morning of forgotten temporary passwords is normal. |
| `email_change` (per acting person) | 1/min, burst 5 | 2/min, burst 20 | Fixing an import's addresses is normal; still never an unlimited `email_taken` oracle. |
| `create_user` (per acting person) | 2/min, burst 20 | unchanged | Each add is a form filled in. |
| `user_activation` (per acting person) | 1/min, burst 20 | 5/min, burst 40 | "Activate all" of 2,000 members (50 a call) runs through. |
| `company_choice` (per person) | 10/min, burst 10 | unchanged | One sign-in or switch spends one or two. |
| `bulk_import` (per company) | 30/min, burst 60 | unchanged | A 10,000-row file fits. |

**Rulings of the fix wave.**

- Ruling: membership-scoped stamp rotations (a role change, switch-off, departure, activation) still rotate the person-wide stamp — the stamp is the only immediate revocation of the acting company's access tokens, and in another company it costs one silent refresh, not a sign-out; decision 2's "rotate their session stamp" is read as the credential changes (reset, email change, new temporary password) — cost if wrong: per-membership stamps, a schema and authn change.
- Ruling: staff means a current (Active or Inactive) member of the platform tenant for decision 3, and an Active one for the credential rule's staff path — a switched-off staff member is still staff's address, but only an Active one acts — cost if wrong: one predicate swap.
- Ruling: a switched-off member's right password answers `403 membership_switched_off` and the attempt is not counted (review M7) — it tells a person who proved the password why, and never locks them out for asking; the refresh's reason stays generic — cost if wrong: a pending refresh reason.

## Consequences

- Imported members are created Inactive and can own leads and manage reports before anyone signs in.
- Every reader that meant "still here" when it read `active` must now read "Active or Inactive", and every reader that meant "may act" stays Active-only; the per-state queries and the hierarchy's `Left` flag carry the distinction.
- Consumers of `identity.membership_deactivated.v1` (CRM custody and hand-over, Tasks hand-over, identity family revocation) move to `identity.membership_left.v1`; switch-off is a new event they ignore except for family revocation.
- A person in two companies loses one refresh in the other company when switched off or marked as left in one; accepted, since the stamp is person-wide.
- One person may hold sessions in several companies over time, but still one device at a time.

## Fitness function

`TestArch_MutatorsEmitEventsOnStateChange` and `TestArch_DomainEventsSealed` hold the four transitions to recording their events; `TestArch_IntegrationEventsHaveTopicMethod`, `TestArch_TopicNamingConvention` and `TestArch_IntegrationEventsAreTenantScopedOrPlatform` hold the three membership topics; `TestArch_SubscribersAreIdempotent` and `TestArch_HandlerNamesConstDefined` hold the revoke and custody handlers. The behaviour is held by the membership domain tests (`TestSwitchOff_*`, `TestActivate_*`, `TestMarkLeft_*`, `TestReactivate_OnlyFromLeft`, `TestReasonMaxChars`, `TestStatus_IsCurrent`), `TestMapping_SwitchedOffEvent`, `TestMapping_ActivatedEvent`, `TestMapping_LeftEvent_CarriesTheHandover` and `TestRevokeFamilies_SwitchedOff_RevokesOnlyThatTenant` (only that company's families end). The switch is held by `TestSwitchCompany_*` and `cmd/api/multi_company_e2e_test.go`, its gates by `TestArch_ImpersonationToken_RefusedExactlyWhereTheListSays` and the self-service route list (`authz_arch_test.go`); the used-once choice token by `TestChooseCompany_SignOutDoesNotReviveTheToken`.
