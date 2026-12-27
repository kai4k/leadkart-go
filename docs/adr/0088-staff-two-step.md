# ADR 0088 — Staff two-step sign-in

**Status:** Accepted (owner, production lane spec 2026-12-17)
**Date:** 2026-12-17
**Amended:** 2026-12-20 (owner): staging and production sign in with email and password only ("We will add captcha to
filter bots. But nothing else is required."). `staff_mfa = optional` is the default and valid in every environment;
`required` is an opt-in by config. Captcha is a separate task.
**Amended:** 2026-12-27: a code lock is never stored without its notice, and only a wrong code is counted (2a).

Number taken at merge (other slices add ADRs in parallel): "ADR staff-two-step" in the spec and plans.

## Context

LeadKart staff reach every company: the operator scope reads any company's data and impersonation writes
with a company admin's authority. A stolen staff password alone must not open that. The spec
(`2026-12-17-production-lane-design.md`, calls 8 and 9 and "Two-step sign-in: order and modes") fixes the
design; this ADR records it.

## Decision

**1. One TOTP factor per person** (`identity.mfa_factors`, one live row per person by a partial unique index),
its secret sealed with AES-256-GCM under a keyring (`LEADKART_IDENTITY__MFA_KEYS`, key id as AAD, older keys
still open), and ten single-use recovery codes stored as HMACs under the key id they were made with, so a
key rotation keeps them working. Nothing is deleted: a factor is revoked with a reason and who did it.

**2. Order at sign-in.** Password, then the factor (or enrolment), then the company choice or the session,
then must-change-password. A person with a confirmed factor is always asked; with `staff_mfa = required` (opt-in)
a platform member with none enrols at first sign-in. With `optional` (the default) nobody new enrols: self-service
only replaces a factor already held (decision 5). The challenge is a
5-minute JWT (audience `leadkart-mfa`) bound to the proved logins' stamps and the session count, five code
attempts each. Anyone with the password can read its payload, so it holds neither value, only a keyed digest
(`bound`) over them and the token's own id: no two tokens can be compared to see whether the person signed in
since. A challenge out of date is refused (`mfa_challenge_expired`) before its code is counted or tried, and
checked again in the transaction of the session. The password's attempt stays counted until the factor is given; each code attempt counts
toward the same 10-try sign-in lockout (15 minutes, the same for everyone); a right code clears it with the
session.

**2a. Wrong codes have a count of their own** (`failed_codes` and `code_locked_until` on the person's row of
`identity.mfa_attempt_budgets`), because the sign-in lockout's 15-minute window can be waited out: nine codes,
a pause, nine more, all day. One count per person, for every company, for sign-in and step-up, for
authenticator and recovery codes, with no window. Each code is counted and tried in one transaction that holds the
count's row until it commits, so parallel codes are never tried more often than the guesses left, and only a wrong
code is committed: a right one is never counted, so one that then opens nothing (a challenge out of date, a
suspended person) leaves no lock behind. Every tenth wrong code in a row sets a lock of 15 minutes doubling per
lock up to 24 hours. While it stands no code is accepted, a right one included, and none is counted. Only a right code
(in the transaction of the session or step-up it opens) or the staff reset of the factor takes the count back to
zero (NIST 800-63B 5.2.2 counts consecutive failures); waiting, a password change, a password reset, new recovery
codes and a replacement authenticator do not. The lock and its one security notice
(`identity.mfa_code_lockout.v1`) commit in one transaction or not at all: when the notice cannot be written,
nothing is counted and the request fails without saying whether the code was right. The login's own lockout,
counted before, still counts the attempt. A right code over a count of five or more must write its notice too, so
an outbox that is down refuses right and wrong tenth codes alike. The password step never reports this lock.

A right code that ends five or more wrong ones no lock told writes one notice too
(`identity.mfa_wrong_codes.v1`, how many), in its own transaction: guesses that stop short of the lock do not
end in silence. Four or fewer are a person mistyping and tell nobody; the codes a lock told are not told again.

*The bound*, for a thief with the password (each code has about 3 chances in a million: a code of the step
before or after is taken):

| The person | Codes tried, at most | Told |
|---|---|---|
| gives no right code meanwhile | 70 in the first 24 hours, then 10 a day | at every lock |
| gives right codes | between two of them: 4 | nothing |
| | or 9 | once, with the right code |
| | or 59 when they are 8 hours apart, 69 when 24 | at every lock before it, and with the right code |

So a person who gives three right codes a day (sign-ins and step-ups) bounds a thief to 12 codes a day nobody
is told of, 27 with three notices, 177 with eighteen. The thief must also know when the person signed in. The token no longer says, but
the countdowns still do: `attempts_left` of a wrong code, and `attempts_left` of a wrong password, which a
sign-in takes back to nine (the password lockout of ADR 0053, open to anyone with the email).

Both notices reach the in-app inbox only, because LeadKart sends no email and has no push channel (ADR 0078): a
person whose codes are locked and who has no open session reads them once they are back in. They are to go out
by the first outside channel there is.

**3. Step-up.** `POST /auth/step-up` records a step-up on the session (`refresh_token_families.step_up_at`,
carried by every refresh, company choice and switch; the access token's `step_up_at` claim). Starting
impersonation needs one in the last 5 minutes (Go); entering another company's scope needs one in the last
5 minutes (the BFF, from capabilities); every request into another company needs one in the last 8 hours
(Go, `authn.TenantScope`, header and path doors). The operator's own company never asks. A gate asks only a
person with a live factor (for the scope gate the token's `amr` or, outside `required`, the factor bit of the
session guard, the security stamp's cached entry; the factor row for impersonation) or every operator when
the mode is required. A lapsed window is `403 step_up_required`.

**4. Wrong codes on signed-in routes are 403** `mfa_code_invalid {attempts_left}` with no
`WWW-Authenticate`, so the BFF never refreshes and replays one (each counts once).

**5. Self-service** (`/auth/me/mfa*`): enrol (staff who hold a factor only: a replacement, with a step-up in the
last 5 minutes on the start and on the confirmation; the held factor stays live until the replacement is
confirmed, then ends in that transaction; anyone else `403 mfa_not_offered`), confirm (answers the codes,
never a token), replace the recovery codes (after a
step-up). LeadKart staff reset a lost factor (`POST /platform/persons/{id}/mfa-resets`, reason 10 to 500,
never oneself, staff's by a super user only): the factor and codes are revoked, every login's stamp
rotates and every session ends. A reset and a recovery code used are security notices in the person's
inbox (`account_security`).

**5a. The way back for a sole super user.** Nobody can reset them through the API: never oneself, and staff by a
super user only. `cmd/mfa-reset --email --reason`, run on the server, does it through the staff reset's own
function (`MfaServerResetHandler` over `MfaResetHandler`), so there is one rule for what a reset does. It asks for
no authority, because whoever holds the database's credentials has it already, and no route reaches it. The
revocation, `identity.mfa_reset.v1` (nil `by_person_id`) and the audit row name no person; the row
(`mfa_reset.factor_reset`, in the same transaction) holds the reason. It never resets a password: with both, one
command on the server would be a whole sign-in. Not in `cmd/bootstrap`, a seeder that never restores access. After
any reset the next one to sign in with the password enrols, so the person must be ready
(`docs/runbooks/locked-out-super-user.md`). Two super users make it unnecessary.

**6. No replay capture.** The MFA routes under `/api/v1/auth/` are outside the `X-Command-Id` store (their
answers hold secrets or tokens and a stored copy would be permanent); only `mfa-resets` replays
(`TestArch_MfaRoutesHaveNoReplayCapture`).

## Consequences

- Every MFA limit is shared by every replica, none in process: a challenge's code attempts and its single use
  on its row (`identity.mfa_challenges`), the per-person budget (`RateLimit.Mfa`, a GCRA on
  `identity.mfa_attempt_budgets`), the count of wrong codes and its lock (the same row) and the lockout on the
  logins.
- Someone who holds a person's password or session can keep the person's codes locked, up to 24 hours at a
  time. The person is told at every lock; the way out is a new password (the attacker no longer reaches the
  code step) and a staff reset of the factor, which ends the lock.
- In `optional` mode both gates ask every holder of a live factor: the scope gate reads the session guard's
  factor bit (`identity:session_guards:v2`, at most 30 s behind a reset, which also rotates the stamps), so a
  token whose `amr` lacks the factor is not stepped up. A person with no factor passes both gates.
- A self enrolment is a replacement: the held factor stays live until the replacement is confirmed, so one
  never confirmed leaves the person exactly as protected as before.

## Fitness function

- `TestArch_MfaRoutesHaveNoReplayCapture` (`internal/architecture/mfa_no_replay_arch_test.go`): every MFA route
  the spec documents under `/api/v1/auth/` is ineligible for `X-Command-Id` capture; `mfa-resets` replays.
- `TestOpenAPI_MfaCodeFormats` (`internal/identity/ports/mfa_openapi_test.go`): the spec's code formats are the
  domain's.
- `TestTenantScope_StepUpWindow` (`internal/identity/ports/authn/step_up_window_test.go`): the 8-hour scope gate,
  both doors, both modes.
- The `TestMfaCodes_*` tests (`internal/identity/app/command/mfa_login_test.go` and
  `mfa_code_attempt_test.go`): the code lock's rules, the waited-out window, a simulated five days of the best
  attack, the order of one attempt and the notice of wrong codes; `TestCodeCount_WhatMayBeTriedBetweenTwoRightCodes`
  (`internal/identity/domain/mfa/code_lock_test.go`): the bound for a person who signs in; `MfaCodeCountsContract`
  (`internal/identity/identitytest`) holds the SQL statements to the domain's rule.
- `TestCodeLock_CommitsWithItsNoticeOrNotAtAll` (`internal/identity/adapters/mfa_code_lock_atomic_integration_test.go`):
  on Postgres, a right tenth code that opens nothing and a tenth wrong code over a refused outbox leave the count at
  nine with no lock.
- `TestMfaServerReset_*` (`internal/identity/app/command/mfa_server_reset_test.go`) and `cmd/mfa-reset`'s integration
  test: the server reset does what the staff reset does, is audited with no actor, and leaves the password alone.
- `TestMfaChallenge_TheTokenTellsNothingThatChangesWithASignIn` (`internal/identity/app/jwt/mfa_challenge_test.go`).
- The end-to-end suites `cmd/api/mfa_login_integration_test.go` and `cmd/api/mfa_step_up_integration_test.go` (sign-in order,
  lockout counts, parallel wrong codes, step-up, impersonation gate, self-service, reset).
