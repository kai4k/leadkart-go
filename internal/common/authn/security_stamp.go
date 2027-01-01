package authn

import (
	"context"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// StampValidator is the consumer-side interface RequireFreshStamp needs
// from a [adapters.SecurityStampValidator]. Declared here per Cheney
// "accept interfaces, return structs" so middleware tests can substitute
// in-memory fakes without standing up Redis + miniredis just to assert
// the composition shape.
//
// IsFresh answers both per-request checks from ONE stored read (the person's stamp and
// their one current session, cached together):
//   - stampFresh: the stored stamp matches claimStamp (false also for an empty personID).
//   - sessionCurrent: claimSession (the token's family_id) is the person's one current
//     session (one device at a time, owner decision 2026-11-29); false when they signed
//     in on another device since → 401 session_replaced.
//   - err: repository / cache transport failure → 401 unauthenticated.
type StampValidator interface {
	IsFresh(ctx context.Context, personID, claimStamp, claimSession string) (stampFresh, sessionCurrent bool, err error)
}

// SessionValidator is the second capability RequireFreshStamp asks of the same
// validator value it already receives on every route: whether the impersonation
// session a token names is still alive. A validator that does not implement it
// cannot vouch for any impersonation token, so those tokens are refused (fail
// closed); an ordinary token never reaches it.
//
// IsSessionLive contract:
//   - (true, nil)  - the session exists, has not expired, belongs to operatorID
//     and targets tenantID.
//   - (false, nil) - it does not (ended, expired, someone else's, other tenant).
//   - (_, err)     - the store failed: 401 unauthenticated.
//
// EndSession ends a session the gate found dead because its operator's stamp rotated or the operator
// signed in elsewhere, so the session is over in the store and in the trail (its end event with why,
// review AUD N-2), not only for this token. It is fire and forget: the token is refused either way.
type SessionValidator interface {
	IsSessionLive(ctx context.Context, sessionID, operatorID string, tenantID tenancy.ID) (bool, error)
	EndSession(ctx context.Context, sessionID string, why string)
}

// errCodeStaleToken signals that the bearer's signature/expiry checks
// passed, but the carried `security_stamp` claim no longer matches the
// stored stamp. Distinct from `unauthenticated` so the SPA can
// differentiate "your token is bad" vs. "your session was revoked
// out from under you" (e.g. password rotation on another device,
// admin global-suspend) and prompt re-login with the right copy.
//
// Auth0 / Okta canon: rotating a session-validation key + refresh
// window of ~30s. Stripe API "session expired" precedent — distinct
// status from raw 401-invalid-token.
const errCodeStaleToken = "stale_token"

// errCodeSessionReplaced signals that the token's session (its family_id) is no
// longer the person's one current session: they signed in on another device, which
// ended this one (one device at a time, owner decision 2026-11-29). Distinct from
// stale_token (refresh and carry on) and from unauthenticated: the BFF clears the
// session and the sign-in page says "You were signed out because you signed in on
// another device". The refresh token of the ended session is revoked too, so a
// refresh answers refresh_rejected with reason session_replaced.
const errCodeSessionReplaced = "session_replaced"

// RequireFreshStamp gates a handler on a verified JWT AND a fresh
// security stamp. Composes [RequireAuth] (signature + expiry + tenant-
// claim binding) with a per-request stamp-vs-stored comparison.
//
// Reaction times:
//   - Fast path (cache hit on the validator's HybridCache facade):
//     ≈microseconds — L1 ristretto + atomic claim compare.
//   - Slow path (cache miss): one Postgres roundtrip via the facade's
//     read-through factory, singleflight-coalesced across concurrent
//     misses for the same Person.
//
// Why this exists:
//
// JWT signature alone cannot revoke a session in-flight — the signing
// key is valid until rotation, and rotation is rare (security.md key-
// history grace window). The security-stamp claim is the per-Person
// nonce minted at every credential-rotation event (password/email
// change, global suspend); rotating it on the stored
// Person while leaving the in-flight JWT unrotated is what makes the
// session "revoked" in <=30s without a stateful blacklist on every
// request.
//
// Subscribers downstream of those rotation events ALSO call
// SecurityStampCache.Invalidate to close the eventual-consistency
// window faster than the 30s TTL would (defense-in-depth — a
// forwarder-lag spike doesn't extend the staleness window).
//
// Doctrine sources:
//   - `audit-checklist.md §12b` "Cache facade per concern" — the
//     validator wraps a typed facade, never raw HybridCache.
//   - `security.md` "SecurityStamp rotation triggers" — what mutates
//     the stamp + therefore which subscribers must Invalidate the cache.
//   - Auth0 / Okta session-validation refresh window (~30s) — the TTL
//     fallback when subscriber invalidation hasn't propagated yet.
//
// Use this middleware on every authenticated route that mutates
// security-relevant state OR returns the caller's identity/profile.
// Routes that ARE the rotation event itself (e.g. POST /auth/refresh,
// which mints a new family + rotates the stamp on the Person) MUST
// keep RequireAuth — gating refresh on a freshness check it itself
// invalidates is an obvious re-entry trap.
func RequireFreshStamp(verifier Verifier, validator StampValidator) func(http.Handler) http.Handler {
	if verifier == nil {
		panic("authn: RequireFreshStamp verifier required")
	}
	if validator == nil {
		panic("authn: RequireFreshStamp validator required")
	}
	auth := RequireAuth(verifier)
	return func(next http.Handler) http.Handler {
		return auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, ok := ClaimsFromContext(r.Context())
			if !ok {
				// Defensive: RequireAuth should have either populated or
				// short-circuited; this branch is a wiring bug. Treat as
				// unauthenticated rather than panic — failing closed beats
				// crashing the server.
				writeError(w, http.StatusUnauthorized, errCodeUnauthenticated,
					"missing claims")
				return
			}
			if v := callerFreshness(r.Context(), validator, c); v != callerFresh {
				endDeadSession(r.Context(), validator, c, v)
				v.refuse(w)
				return
			}
			// An impersonation token never reaches the platform plane or the pinned
			// self-service / cross-tenant routes (plan D9): ONE list, checked here for
			// every route, after the session proved alive (a dead session is 401 first).
			// ImpersonationRefused fails closed: no route pattern means refused.
			if c.Act != nil && ImpersonationRefused(r.Pattern) {
				httpanswer.WriteImpersonationRefused(w)
				return
			}
			// A session opened before the company was suspended must not keep writing
			// into it (review G2c N1). Reads stay open; the lookup is the header scope's.
			if c.Act != nil && !isReadMethod(r.Method) && !impersonatedTenantActive(w, r, c) {
				return
			}
			// Forced password change (plan D8): a token minted for a person who still
			// holds a temporary credential reaches the pinned allowlist and nothing
			// else. Checked here, once, for every authenticated route: a route that
			// is added later is blocked unless it is added to the allowlist.
			if c.MustChangePassword && !pendingPasswordChangeAllowed(r) {
				writeForbidden(w, errCodePasswordChangeRequired, "password change required before using this endpoint")
				return
			}
			r, err := resolvePlatformTenant(r)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, errCodeInternal, "authorization is temporarily unavailable")
				return
			}
			// Only a caller whose token AND stamp are valid gets the operator
			// X-Tenant-Id scope validated, looked up and audited (ADR 0068 D7).
			scoped, ok := applyScope(w, r, c)
			if !ok {
				return
			}
			next.ServeHTTP(w, scoped)
		}))
	}
}

// freshness is the verdict on whether a verified token's caller is still current: its session, its
// security stamp and, for an impersonation token, its impersonation session. RequireFreshStamp refuses
// every verdict but [callerFresh] with its own 401; the audit of refusals before routing treats a caller
// who is not fresh as anonymous (ADR 0087 decision 5).
type freshness int

const (
	callerFresh freshness = iota
	// claimsMissing: empty sub, security_stamp or family_id. A JWT-issuance bug (login and refresh
	// populate all three, and an impersonation token carries its operator's session): unauthenticated,
	// defense-in-depth against an attacker who crafts or strips the stamp claim after compromising the
	// signing key (RFC 8725 §3.1 alg-confusion mitigation lives in the token verifier; this is the second layer).
	claimsMissing
	// freshnessUnknown: the repository or cache transport failed. Fail closed per security.md "fail
	// closed on auth"; the generic 401 shape matches RequireAuth's verify failure so an attacker cannot
	// tell an internal error from a stale token.
	freshnessUnknown
	// sessionReplaced: one device at a time, a sign-in elsewhere ended this session whatever the stamp
	// says. Judged before the stamp, so the answer names why the session is over rather than inviting
	// a refresh that would be refused.
	sessionReplaced
	// stampStale: the stamp rotated (password change, global suspend, ...).
	stampStale
	// impersonationUnvalidatable: the validator cannot vouch for impersonation sessions (fail closed).
	impersonationUnvalidatable
	// impersonationEnded: an impersonation token is only as alive as its session (ADR 0069 D2): ended,
	// expired, or not this operator's or this company's session.
	impersonationEnded
	// impersonationUnknown: the session store failed.
	impersonationUnknown
)

// callerFreshness judges c against validator. Ordinary tokens pay one cached stamp read; an
// impersonation token also one session-store read. The act subject must be the token's own subject
// (the operator whose stamp was just checked).
func callerFreshness(ctx context.Context, validator StampValidator, c *tokenclaims.Claims) freshness {
	personID := strings.TrimSpace(c.Subject)
	claimStamp := strings.TrimSpace(c.SecurityStamp)
	claimSession := strings.TrimSpace(c.FamilyID)
	if personID == "" || claimStamp == "" || claimSession == "" {
		return claimsMissing
	}
	fresh, current, err := validator.IsFresh(ctx, personID, claimStamp, claimSession)
	switch {
	case err != nil:
		return freshnessUnknown
	case !current:
		return sessionReplaced
	case !fresh:
		return stampStale
	case c.Act == nil:
		return callerFresh
	}
	sv, ok := validator.(SessionValidator)
	if !ok {
		return impersonationUnvalidatable
	}
	sessionID, operatorID := strings.TrimSpace(c.Act.SessionID), strings.TrimSpace(c.Act.Sub)
	if sessionID == "" || operatorID == "" || operatorID != personID {
		return impersonationEnded
	}
	live, err := sv.IsSessionLive(ctx, sessionID, operatorID, tenancy.ID(strings.TrimSpace(c.TenantID)))
	switch {
	case err != nil:
		return impersonationUnknown
	case !live:
		return impersonationEnded
	}
	return callerFresh
}

// endDeadSession ends the impersonation session of a token whose operator is no longer current (the
// stamp rotated, or a sign-in elsewhere replaced the session), when the validator can.
func endDeadSession(ctx context.Context, validator StampValidator, c *tokenclaims.Claims, v freshness) {
	ender, ok := validator.(SessionValidator)
	if c.Act == nil || !ok {
		return
	}
	switch v {
	case stampStale:
		ender.EndSession(ctx, strings.TrimSpace(c.Act.SessionID), EndStampRotated)
	case sessionReplaced:
		ender.EndSession(ctx, strings.TrimSpace(c.Act.SessionID), EndSignedInElsewhere)
	default:
	}
}

// refuse writes the 401 of a verdict other than [callerFresh].
func (f freshness) refuse(w http.ResponseWriter) {
	switch f {
	case callerFresh:
		return
	case claimsMissing:
		writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "token missing sub, security_stamp or family_id claim")
	case freshnessUnknown:
		writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "stamp validation failed")
	case sessionReplaced:
		writeError(w, http.StatusUnauthorized, errCodeSessionReplaced, "signed in on another device")
	case stampStale:
		writeError(w, http.StatusUnauthorized, errCodeStaleToken, "session has been revoked")
	case impersonationUnvalidatable:
		writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "impersonation sessions cannot be validated")
	case impersonationEnded:
		writeError(w, http.StatusUnauthorized, errCodeStaleToken, "impersonation session has ended")
	case impersonationUnknown:
		writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "impersonation session validation failed")
	}
}

// Why a session ended, as [SessionValidator.EndSession] is told: the values of identity's
// impersonation.EndStampRotated / EndSignedInElsewhere (a test in identity pins them together).
const (
	EndStampRotated      = "stamp_rotated"
	EndSignedInElsewhere = "signed_in_elsewhere"
)
