# ADR 0088 — Staff two-step sign-in

**Status:** Accepted (owner, production lane spec 2026-12-17)
**Date:** 2026-12-17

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
then must-change-password. A person with a confirmed factor is always asked; with `staff_mfa = required`
(production refuses `optional`) a platform member with none enrols at first sign-in. The challenge is a
5-minute JWT (audience `leadkart-mfa`) bound to the proved logins' stamps and the session count, five code
attempts each. The password's attempt stays counted until the factor is given; each code attempt counts
toward the same 10-try lockout; a right code clears it with the session.

**3. Step-up.** `POST /auth/step-up` records a step-up on the session (`refresh_token_families.step_up_at`,
carried by every refresh, company choice and switch; the access token's `step_up_at` claim). Starting
impersonation needs one in the last 5 minutes (Go); entering another company's scope needs one in the last
5 minutes (the BFF, from capabilities); every request into another company needs one in the last 8 hours
(Go, `authn.TenantScope`, header and path doors). The operator's own company never asks. A gate asks only a
person with a live factor (the token's `amr` for the scope gate, the factor row for impersonation) or every
operator when the mode is required. A lapsed window is `403 step_up_required`.

**4. Wrong codes on signed-in routes are 403** `mfa_code_invalid {attempts_left}` with no
`WWW-Authenticate`, so the BFF never refreshes and replays one (each counts once).

**5. Self-service** (`/auth/me/mfa*`): enrol (a step-up to replace a factor held; the held one ends when the
new one is created), confirm (answers the codes, never a token), replace the recovery codes (after a
step-up). LeadKart staff reset a lost factor (`POST /platform/persons/{id}/mfa-resets`, reason 10 to 500,
never oneself, staff's by a super user only): the factor and codes are revoked, every login's stamp
rotates and every session ends. A reset and a recovery code used are security notices in the person's
inbox (`account_security`).

**6. No replay capture.** The MFA routes under `/api/v1/auth/` are outside the `X-Command-Id` store (their
answers hold secrets or tokens and a stored copy would be permanent); only `mfa-resets` replays
(`TestArch_MfaRoutesHaveNoReplayCapture`).

## Consequences

- Every MFA limit is shared by every replica, none in process: a challenge's code attempts and its single use
  on its row (`identity.mfa_challenges`), the per-person budget (`RateLimit.Mfa`, a GCRA on
  `identity.mfa_attempt_budgets`) and the lockout on the logins.
- In `optional` mode the scope gate reads the token's `amr`: a person who enrols during a session is asked
  from their next sign-in. Production runs `required`.
- A self enrolment that is never confirmed leaves the person without a factor (one live factor per person);
  in `required` the next sign-in enrols again.

## Fitness function

- `TestArch_MfaRoutesHaveNoReplayCapture` (`internal/architecture/mfa_no_replay_arch_test.go`): every MFA route
  the spec documents under `/api/v1/auth/` is ineligible for `X-Command-Id` capture; `mfa-resets` replays.
- `TestOpenAPI_MfaCodeFormats` (`internal/identity/ports/mfa_openapi_test.go`): the spec's code formats are the
  domain's.
- `TestTenantScope_StepUpWindow` (`internal/identity/ports/authn/step_up_window_test.go`): the 8-hour scope gate,
  both doors, both modes.
- The end-to-end suites `cmd/api/mfa_login_e2e_test.go` and `cmd/api/mfa_step_up_e2e_test.go` (sign-in order,
  lockout counts, step-up, impersonation gate, self-service, reset).
