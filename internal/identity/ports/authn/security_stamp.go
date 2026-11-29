package authn

import (
	"context"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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
type SessionValidator interface {
	IsSessionLive(ctx context.Context, sessionID, operatorID string, tenantID tenant.ID) (bool, error)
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
			personID := strings.TrimSpace(c.Subject)
			claimStamp := strings.TrimSpace(c.SecurityStamp)
			claimSession := strings.TrimSpace(c.FamilyID)
			if personID == "" || claimStamp == "" || claimSession == "" {
				// A token with empty sub, security_stamp or family_id is a
				// JWT-issuance bug: login and refresh populate all three, and an
				// impersonation token carries its operator's session. Treat
				// as unauthenticated — defense-in-depth against an attacker
				// who crafts/strips the stamp claim after compromising the
				// signing key (RFC 8725 §3.1 alg-confusion mitigation lives
				// in jwt.Verify; this is the second layer).
				writeError(w, http.StatusUnauthorized, errCodeUnauthenticated,
					"token missing sub, security_stamp or family_id claim")
				return
			}
			fresh, current, err := validator.IsFresh(r.Context(), personID, claimStamp, claimSession)
			if err != nil {
				// Repository / cache-transport failure. Fail closed per
				// `security.md` "fail closed on auth" — operators read the
				// upstream platform-middleware log row to triage. The
				// generic 401 shape matches RequireAuth's verify-failure
				// path so an attacker can't probe "did the validator hit
				// an internal error vs. a real stale token?" via response
				// differentiation.
				writeError(w, http.StatusUnauthorized, errCodeUnauthenticated,
					"stamp validation failed")
				return
			}
			// One device at a time: a sign-in elsewhere ended this session, whatever the
			// stamp says. Checked before the stamp, so the answer names the reason the
			// session is over rather than inviting a refresh that would be refused.
			if !current {
				writeError(w, http.StatusUnauthorized, errCodeSessionReplaced,
					"signed in on another device")
				return
			}
			if !fresh {
				writeError(w, http.StatusUnauthorized, errCodeStaleToken,
					"session has been revoked")
				return
			}
			// An impersonation token is only as alive as its session (ADR 0069 D2):
			// ended, expired, or not this operator's / this tenant's session means
			// the token is dead on every route. Ordinary tokens carry no act claim
			// and pay nothing here (one nil check, no I/O).
			if c.Act != nil && !sessionLive(w, r, validator, c) {
				return
			}
			// An impersonation token never reaches the platform plane or the pinned
			// self-service / cross-tenant routes (plan D9): ONE list, checked here for
			// every route, after the session proved alive (a dead session is 401 first).
			// ImpersonationRefused fails closed: no route pattern means refused.
			if c.Act != nil && ImpersonationRefused(r.Pattern) {
				writeForbidden(w, errCodeImpersonationNotAllowed, "not available during an impersonation session")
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

// sessionLive answers whether the impersonation session c names is alive and
// writes the 401 itself when it is not. The act subject must be the token's own
// subject (the operator whose stamp was just checked).
func sessionLive(w http.ResponseWriter, r *http.Request, validator StampValidator, c *jwt.Claims) bool {
	sv, ok := validator.(SessionValidator)
	if !ok {
		writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "impersonation sessions cannot be validated")
		return false
	}
	sessionID, operatorID := strings.TrimSpace(c.Act.SessionID), strings.TrimSpace(c.Act.Sub)
	if sessionID == "" || operatorID == "" || operatorID != strings.TrimSpace(c.Subject) {
		writeError(w, http.StatusUnauthorized, errCodeStaleToken, "impersonation session has ended")
		return false
	}
	live, err := sv.IsSessionLive(r.Context(), sessionID, operatorID, tenant.ID(strings.TrimSpace(c.TenantID)))
	if err != nil {
		writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "impersonation session validation failed")
		return false
	}
	if !live {
		writeError(w, http.StatusUnauthorized, errCodeStaleToken, "impersonation session has ended")
		return false
	}
	return true
}
