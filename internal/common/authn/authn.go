// Package authn hosts the HTTP authentication + authorization middleware
// stack for Identity-protected routes.
//
// Auth posture per `.NET security.md` "Access token" canon, ported:
//
//   - Bearer JWT in the `Authorization` header (header form: `Bearer <token>`).
//     Cookie-based sessions are the BFF concern (LeadKart Web app); the
//     bearer header is the API path covered here.
//   - Per-request verification: signature + expiry + nbf + algorithm-pin
//     (HS256, RFC 8725 §3.1) + kid resolution against the Issuer's
//     current/previous keys. JWT structural failures => 401.
//   - Authorisation: the `permission` claim is multi-valued; middleware
//     factories assert membership of a specific permission name on each
//     request. SuperUser short-circuit: `is_super_user=true` allows the
//     request unconditionally per multi-tenancy.md "SuperUser god-mode".
//   - The verified [tokenclaims.Claims] is stashed on the request context so
//     downstream handlers read identity without re-parsing.
//
// Module placement: lives in `internal/identity/ports/authn` because
// the middleware translates HTTP-layer artefacts (Authorization header,
// 401/403 responses) into Identity-layer types (tokenclaims.Claims, permission
// names) — Mat Ryer 2024 canon for inbound port code.
package authn

import (
	"context"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/actclaim"
	"github.com/leadkart/leadkart-go/internal/common/actor"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// ----- Context key + accessor ----------------------------------------------

// ctxKey is the unexported tag used to stash the verified [tokenclaims.Claims]
// onto the request context. Exported as a method so a future cross-
// package consumer (e.g. a route handler in another module) can read
// the claims without seeing the type.
type ctxKey struct{}

// WithClaims returns a copy of ctx carrying the supplied claims. Used
// by the verification middleware after a successful JWT parse; tests
// can also inject a synthetic claims set.
func WithClaims(ctx context.Context, c *tokenclaims.Claims) context.Context {
	return context.WithValue(ctx, ctxKey{}, c)
}

// ActingAs is [WithClaims] for work done later as a requester, from the claims stored with the request,
// so its row scope is theirs.
func ActingAs(ctx context.Context, c *tokenclaims.Claims) context.Context {
	ctx = WithClaims(ctx, c)
	noteActor(ctx)
	return ctx
}

// ClaimsFromContext returns the verified claims attached to ctx by
// [RequireAuth] or [RequirePermission], plus a presence flag. Returns
// (nil, false) for unauthenticated paths — the middleware short-circuits
// before downstream handlers see those, so a `false` here in handler
// code is a wiring bug.
func ClaimsFromContext(ctx context.Context) (*tokenclaims.Claims, bool) {
	c, ok := ctx.Value(ctxKey{}).(*tokenclaims.Claims)
	if !ok || c == nil {
		return nil, false
	}
	return c, true
}

// ----- Verifier wrapper ----------------------------------------------------

// Verifier is the interface the middleware needs from jwt.Issuer's
// Verify path — declared at the consumer side so tests can substitute
// a fake without spinning a full Issuer with HMAC keys.
type Verifier interface {
	Verify(token string) (*tokenclaims.Claims, error)
}

// ----- Bearer extraction ---------------------------------------------------

const bearerPrefix = "Bearer "

// extractBearer returns the bearer token from the Authorization header,
// or empty string if absent / malformed. Strict per RFC 6750 §2.1: the
// scheme is case-insensitive but the trailing space is required.
func extractBearer(h http.Header) string {
	auth := h.Get("Authorization")
	if len(auth) <= len(bearerPrefix) {
		return ""
	}
	// Case-insensitive scheme compare; preserves original token bytes.
	if !strings.EqualFold(auth[:len(bearerPrefix)], bearerPrefix) {
		return ""
	}
	return strings.TrimSpace(auth[len(bearerPrefix):])
}

// ----- 401 / 403 helpers ---------------------------------------------------

// errCode constants are the wire-stable identifiers consumed by the
// SPA + curl-friendly clients. Mirror the existing
// [internal/identity/ports.ErrCode*] vocabulary; not imported back
// because that package depends on Application services we don't need
// here. Keep these in lockstep with ports/errcodes.go.
const (
	errCodeUnauthenticated = "unauthenticated"
	errCodeForbidden       = "forbidden"
)

// BearerChallenge is the WWW-Authenticate value of every 401 a signed-in route answers (RFC
// 6750). The BFF reads 401 + this header as "refresh silently", so a handler that answers a 401 of
// its own after authn (the company switch's stale_token) sets it too.
const BearerChallenge = `Bearer realm="leadkart"` //nolint:gosec // G101: an auth challenge header value, not a credential

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// RFC 6750: the challenge belongs to 401 only. The BFF reads 401 + this header as
	// "refresh silently", so a 403 or 400 must not carry it.
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", BearerChallenge)
	}
	w.WriteHeader(status)
	// {"error":"<code>","message":"<msg>"} — same shape as ports.ErrorResponse.
	body := `{"error":"` + code + `","message":"` + message + `"}`
	_, _ = w.Write([]byte(body))
}

// writeForbidden answers a 403 with the error body and NO WWW-Authenticate: the
// BFF treats 401 + that header as "refresh silently", and a forbidden request
// is not a stale session.
func writeForbidden(w http.ResponseWriter, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`{"error":"` + code + `","message":"` + message + `"}`))
}

// ----- RequireAuth ---------------------------------------------------------

// RequireAuth verifies the bearer token + stashes the claims on ctx.
// Use as the outer auth gate when an endpoint needs an authenticated
// caller but does not gate on a specific permission. Returns 401 on
// any verification failure (missing header, malformed Bearer, signature
// failure, expiry, kid-unknown).
//
// Logging: deliberately silent on the success path. The verification
// failure is logged at the caller via the platform middleware stack;
// repeating it here would double the row count in audit + tracing.
func RequireAuth(verifier Verifier) func(http.Handler) http.Handler {
	if verifier == nil {
		panic("authn: RequireAuth verifier required")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := extractBearer(r.Header)
			if token == "" {
				writeError(w, http.StatusUnauthorized, errCodeUnauthenticated,
					"missing or malformed Authorization bearer header")
				return
			}
			claims, err := verifier.Verify(token)
			if err != nil {
				writeError(w, http.StatusUnauthorized, errCodeUnauthenticated,
					"invalid token")
				return
			}
			// Bind BOTH the verified claims AND the tenant context onto
			// the request ctx. Downstream repositories run under
			// TxScopeTenant which expects `tenancy.FromContext(ctx)` to
			// resolve — without this bridge, every protected handler
			// would have to re-extract the tenant from claims manually
			// (boilerplate that creep into every endpoint = drift risk).
			//
			// Empty / missing tenant_id claim is a token-shape bug:
			// JWT issuance always populates it. Treat as unauthenticated
			// rather than letting the request reach a handler with an
			// unbound tenant ctx that fails opaquely at the repo layer.
			if strings.TrimSpace(claims.TenantID) == "" {
				writeError(w, http.StatusUnauthorized, errCodeUnauthenticated,
					"token missing tenant_id claim")
				return
			}
			ctx := WithClaims(r.Context(), claims)
			// Who issued the command: the outbox stamps it so the audit
			// row (and /auth/me/activity) knows the actor.
			ctx = actor.WithPerson(ctx, claims.Subject)
			// The operator X-Tenant-Id scope is NOT applied here: RequireFreshStamp
			// applies it after the security stamp passes (ADR 0068 D7), so a
			// revoked token never gets tenant-existence answers.
			ctx = tenancy.WithID(ctx, tenancy.ID(claims.TenantID))
			// Stash the RFC 8693 actor claim on ctx for downstream
			// outbox-writer propagation per ADR 0056. Zero claim
			// (non-impersonation hot path) is a no-op inside
			// actclaim.WithContext — ctx chains stay minimal.
			if claims.Act != nil {
				ctx = actclaim.WithContext(ctx, actclaim.Claim{
					OperatorID: claims.Act.Sub,
					SessionID:  claims.Act.SessionID,
					Reason:     claims.Act.Reason,
					SuperUser:  claims.Act.SuperUser,
				})
			}
			noteActor(ctx)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// ----- RequirePermission ---------------------------------------------------

// RequirePermission gates a handler on (a) a verified + freshness-
// checked JWT AND (b) the named permission appearing in the token's
// `permission` claim. Returns
//
//   - 401 if the token is missing / invalid / stale
//     (delegated to [RequireFreshStamp])
//   - 403 if the token is valid but lacks the permission
//
// SuperUser short-circuit: a token with `is_super_user=true` allows
// the request regardless of the permission claim per
// `multi-tenancy.md` "SuperUser god-mode". The flag is computed once
// at JWT issuance + audited at the action site, so the runtime check
// is just a boolean test.
//
// permName MUST be a known catalogue entry (validated via
// [permission.FromConstant] which panics on unknown — programmer error
// at wiring time, not request time). Pass
// `permission.IdentityPermissions.X.Y`, never a string literal.
//
// The freshness gate runs BEFORE the permission gate so a revoked
// session can never satisfy a permission check, even in the SuperUser
// short-circuit path.
func RequirePermission(verifier Verifier, validator StampValidator, permName string) func(http.Handler) http.Handler {
	if verifier == nil {
		panic("authn: RequirePermission verifier required")
	}
	if validator == nil {
		panic("authn: RequirePermission validator required")
	}
	// Validate the catalogue entry at wiring time — fail-fast.
	_ = permission.FromConstant(permName)

	auth := RequireFreshStamp(verifier, validator)
	return func(next http.Handler) http.Handler {
		return auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, ok := ClaimsFromContext(r.Context())
			if !ok {
				// Defensive: RequireAuth should have either populated or
				// short-circuited; this branch is a wiring bug.
				writeError(w, http.StatusUnauthorized, errCodeUnauthenticated,
					"missing claims")
				return
			}
			if !Satisfies(r.Context(), permName) {
				writeError(w, http.StatusForbidden, errCodeForbidden,
					"missing permission: "+permName)
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}

// ----- RequireAnyPermission ------------------------------------------------

// RequireAnyPermission gates a handler on (a) a verified + freshness-
// checked JWT AND (b) at least ONE of permNames appearing in the
// token's `permission` claim. The disjunctive variant of
// [RequirePermission] — useful when a route is reachable under multiple
// permission paths (e.g. `view` OR `manage` both grant read access).
//
// Returns 401 / 403 on the same shape as [RequirePermission]. SuperUser
// short-circuit applies. Empty permNames slice panics at wiring time
// (programmer error — would let every authenticated request through).
func RequireAnyPermission(verifier Verifier, validator StampValidator, permNames ...string) func(http.Handler) http.Handler {
	if verifier == nil {
		panic("authn: RequireAnyPermission verifier required")
	}
	if validator == nil {
		panic("authn: RequireAnyPermission validator required")
	}
	if len(permNames) == 0 {
		panic("authn: RequireAnyPermission requires ≥1 permission name")
	}
	for _, p := range permNames {
		_ = permission.FromConstant(p)
	}

	auth := RequireFreshStamp(verifier, validator)
	return func(next http.Handler) http.Handler {
		return auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, ok := ClaimsFromContext(r.Context())
			if !ok {
				writeError(w, http.StatusUnauthorized, errCodeUnauthenticated,
					"missing claims")
				return
			}
			for _, p := range permNames {
				if Satisfies(r.Context(), p) {
					next.ServeHTTP(w, r)
					return
				}
			}
			writeError(w, http.StatusForbidden, errCodeForbidden,
				"missing any of: "+strings.Join(permNames, ", "))
		}))
	}
}

// ----- RequirePlatform -----------------------------------------------------

// PlatformTenantSlug is the canonical slug for the platform tenant,
// re-exported from the single source of truth [tenancy.PlatformSlug] so
// platform-tier middleware (see [RequirePlatform]) and the login command
// that mints the is_platform claim can never disagree on which tenant is
// privileged. Used as a defense-in-depth anchor.
const PlatformTenantSlug = tenancy.PlatformSlug

// RequirePlatform gates a handler on (a) a verified + freshness-
// checked JWT AND (b) the `is_platform=true` claim AND (c) the
// `tenant_slug == "platform"` claim — i.e. the caller's Membership is
// in the Platform tenant. Drives access to platform-tier endpoints
// under `/api/v1/platform/...` per `multi-tenancy.md` "Platform admin
// endpoints" (rate-limited 600/min per operator).
//
// The slug anchor is defense-in-depth (per migration 20260507000008
// audit-pass discussion): even if a buggy code path mints a JWT with
// is_platform=true for a non-platform tenant, the slug check catches
// it before the handler runs. Login MUST set tenant_slug honestly —
// it does, since the slug is read from identity.tenants where slug is
// UNIQUE.
//
// Returns 401 if the token is missing/invalid/stale; 403 if any of
// the three checks fail (collapsed into one error to avoid leaking
// which gate failed). SuperUser implies platform membership in
// v0.3+ (SuperAdmin role only seeded on the platform tenant); for
// v0.2 the two flags are checked independently.
func RequirePlatform(verifier Verifier, validator StampValidator) func(http.Handler) http.Handler {
	if verifier == nil {
		panic("authn: RequirePlatform verifier required")
	}
	if validator == nil {
		panic("authn: RequirePlatform validator required")
	}
	auth := RequireFreshStamp(verifier, validator)
	return func(next http.Handler) http.Handler {
		return auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, ok := ClaimsFromContext(r.Context())
			if !ok {
				writeError(w, http.StatusUnauthorized, errCodeUnauthenticated,
					"missing claims")
				return
			}
			// Defense-in-depth: BOTH the is_platform flag AND the
			// slug anchor must agree. Either-or would let an attacker
			// who can forge a JWT (or a buggy issuer path) bypass with
			// just one of the two.
			if !IsPlatformOperator(c) {
				writeError(w, http.StatusForbidden, errCodeForbidden,
					"platform-tier access required")
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}

// RequirePlatformGate returns the factory for platform-tier routes: the
// platform-tenant anchor ([RequirePlatform]) AND every named permission
// ([RequirePermission], i.e. the one [Satisfies] decision). Membership of the
// platform tenant proves nothing on its own (is_platform is minted from the
// tenant slug), so a platform route must name the permission that authorises
// it; the factory panics at wiring time when none is given.
//
// It is also the ONE place platform routes attribute the operator: once every
// gate has passed, a request with no act claim yet (no header scope, no path
// re-bind, no impersonation) gets {OperatorID: caller, Reason:
// [ScopeActReasonPlatform]}, so suspend, delete and the platform
// module's writes leave act_operator_id on their outbox rows. An existing
// claim is never overwritten.
//
//	platform := authn.RequirePlatformGate(verifier, validator)
//	mux.Handle("POST /api/v1/tenants/{tenantId}/suspend", platform(p.Tenants.Suspend)(h))
func RequirePlatformGate(verifier Verifier, validator StampValidator) func(permNames ...string) func(http.Handler) http.Handler {
	anchor := RequirePlatform(verifier, validator)
	return func(permNames ...string) func(http.Handler) http.Handler {
		if len(permNames) == 0 {
			panic("authn: RequirePlatformGate requires ≥1 permission name")
		}
		gates := make([]func(http.Handler) http.Handler, len(permNames))
		for i, n := range permNames {
			gates[i] = RequirePermission(verifier, validator, n)
		}
		return func(next http.Handler) http.Handler {
			next = attributePlatformOperator(next)
			for i := len(gates) - 1; i >= 0; i-- {
				next = gates[i](next)
			}
			return anchor(next)
		}
	}
}

// attributePlatformOperator is the innermost wrapper of [RequirePlatformGate]:
// it stamps the caller as the operator when no act claim is on the context yet.
func attributePlatformOperator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, has := actclaim.FromContext(r.Context()); !has {
			if c, ok := ClaimsFromContext(r.Context()); ok {
				r = r.WithContext(actclaim.WithContext(r.Context(),
					actclaim.Claim{OperatorID: c.Subject, Reason: ScopeActReasonPlatform}))
				noteActor(r.Context())
			}
		}
		next.ServeHTTP(w, r)
	})
}
