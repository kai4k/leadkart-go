# ADR 0093 — Sign-in captcha (ALTCHA proof of work)

**Status:** Accepted
**Date:** 2026-12-20

Builds on [ADR 0068](0068-authorization-hardening.md) D11 (sign-in limits).

## Context

Sign-in is email and password only. Since 2026-11-29 it has no per-address limit (an office shares one address), so nothing slows a bot that tries one password against many addresses. The owner asked for a captcha, and nothing else.

## Decision

**1. ALTCHA, self-hosted.** A proof of work checked by this service with `github.com/altcha-org/altcha-lib-go/v2`; no third party sees a sign-in. PBKDF2/SHA-256 at cost 5000, with the number drawn from 1000 to 2999.

**2. Stateless issue, single use.** `GET /api/v1/auth/login/challenges` signs a challenge with `Identity.CaptchaKey` (HMAC), valid 5 minutes. Nothing is stored until a solution is used; its signature is then spent until the challenge expires.

**3. Checked first.** The login command verifies the solution before any account lookup or password work, so a refusal (`422 captcha_required` or `captcha_invalid`) says nothing about an account. A malformed email or body is still refused by the handler before the command, as before.

**4. Redis down.** Spent signatures are kept in this process and in Redis. While Redis is unreachable a solution is single-use per process only (once per replica) and a warning is logged; sign-in is never refused for it, as the in-memory sign-in limits never are.

**5. Setting.** `LEADKART_IDENTITY__SIGN_IN_CAPTCHA` is `off` (default) or `required`; `LEADKART_IDENTITY__CAPTCHA_KEY` is a strong secret of its own. `required` without it fails startup. Every environment stays `off` until the web widget ships.

## Consequences

- With `required`, every sign-in needs one challenge, so the challenge route's per-address limit (120 a minute, burst 60; `LEADKART_RATE_LIMIT__CAPTCHA_CHALLENGE__*`) also bounds sign-ins per address. This narrows the 2026-11-29 ruling: a few dozen people behind one address are unaffected, 200 signing in within a minute would meet `429`. Raise the limit for such a company.
- A proof of work raises the cost of each attempt; it does not stop a determined attacker. The per-person lock and limit still hold.
- A non-browser client that signs in (`cmd/import-workbook`) cannot sign in while the setting is `required`.

## Fitness function

- `TestSignInCaptcha_ASolvedChallengeWorksOnce`, `TestSignInCaptcha_TheChallengeExpiresShortly`, `TestSignInCaptcha_Refusals` — single use, expiry, forged and tampered solutions.
- `TestLogin_CaptchaIsCheckedBeforeTheAccountIsLookedUp` — decision 3.
- `TestE2E_Login_RequiredCaptcha`, `TestE2E_Login_CaptchaOffChangesNothing` — the wire contract and the `off` setting.
