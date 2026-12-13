package authn_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// fakeStampValidator is the consumer-side fake for [authn.StampValidator].
// Production wires *adapters.SecurityStampValidator (which fronts the
// HybridCache + Postgres read-through). Tests substitute this so they
// don't need miniredis just to assert middleware composition.
type fakeStampValidator struct {
	wantPersonID string
	wantStamp    string
	fresh        bool
	// replaced reports the token's session as no longer the person's current one (one
	// device at a time); false = current.
	replaced   bool
	err        error
	calls      atomic.Int64
	gotSession string
}

func (f *fakeStampValidator) IsFresh(_ context.Context, personID, claimStamp, claimSession string) (bool, bool, error) {
	f.calls.Add(1)
	f.gotSession = claimSession
	if f.err != nil {
		return false, false, f.err
	}
	if f.wantPersonID != "" && personID != f.wantPersonID {
		return false, false, nil
	}
	if f.wantStamp != "" && claimStamp != f.wantStamp {
		return false, !f.replaced, nil
	}
	return f.fresh, !f.replaced, nil
}

const (
	stampPersonID = "01999999-aaaa-7000-8000-aaaaaaaaaaaa"
	stampFresh    = "00000000-0000-7000-8000-000000000001"
	stampStale    = "00000000-0000-7000-8000-000000000099"
	stampSession  = "00000000-0000-7000-8000-0000000000f1"
)

// freshClaims returns a Claims with sub + security_stamp + tenant_id + family_id
// populated — the shape every production JWT carries.
func freshClaims(stamp string) *jwt.Claims {
	c := &jwt.Claims{
		TenantID:      "tenant-test",
		SecurityStamp: stamp,
		FamilyID:      stampSession,
	}
	c.Subject = stampPersonID
	return c
}

// One device at a time (owner decision 2026-11-29): a token whose session is no longer
// the person's current one (they signed in on another device) answers 401
// session_replaced, a code of its own so the web can say why, with the RFC 6750
// challenge like every 401; never stale_token, never the next handler.
func TestRequireFreshStamp_ReplacedSession_Returns401SessionReplaced(t *testing.T) {
	t.Parallel()
	for name, fresh := range map[string]bool{"fresh stamp": true, "stale stamp too": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stamp := &fakeStampValidator{fresh: fresh, replaced: true}
			rec, s := serveWith(t, freshClaims(stampFresh), stamp)
			body, _ := io.ReadAll(rec.Body)
			if rec.Code != http.StatusUnauthorized || s.called {
				t.Fatalf("status %d called %v; want 401 and no next", rec.Code, s.called)
			}
			if !strings.Contains(string(body), `"session_replaced"`) || strings.Contains(string(body), "stale_token") {
				t.Fatalf("body %q; want the session_replaced code", body)
			}
			if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
				t.Fatalf("WWW-Authenticate: got %q want Bearer challenge", got)
			}
			if stamp.gotSession != stampSession {
				t.Fatalf("validator asked about session %q, want the token's family_id %q", stamp.gotSession, stampSession)
			}
		})
	}
}

// Every production token names its session; one that does not is a token-shape bug
// and is refused like a missing stamp, without asking the validator.
func TestRequireFreshStamp_NoSessionClaim_Returns401Unauthenticated(t *testing.T) {
	t.Parallel()
	c := freshClaims(stampFresh)
	c.FamilyID = "  "
	stamp := &fakeStampValidator{fresh: true}
	rec, s := serveWith(t, c, stamp)
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusUnauthorized || s.called || !strings.Contains(string(body), `"unauthenticated"`) {
		t.Fatalf("status %d called %v body %q; want 401 unauthenticated", rec.Code, s.called, body)
	}
	if stamp.calls.Load() != 0 {
		t.Fatal("the validator was asked about a token that names no session")
	}
}

// An impersonation session lives inside the operator's own device session: when the
// operator signs in on another device the impersonation token minted from the
// replaced session answers session_replaced too, before any impersonation lookup.
func TestRequireFreshStamp_ImpersonationToken_EndsWithTheOperatorsDeviceSession(t *testing.T) {
	t.Parallel()
	v := &sessionStampValidator{fakeStampValidator: fakeStampValidator{fresh: true, replaced: true}, live: true}
	rec, _ := serveWith(t, impersonationClaims(stampPersonID, stampPersonID, "sess-1"), v)
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(string(body), `"session_replaced"`) || v.sessionCalls.Load() != 0 {
		t.Fatalf("status %d body %q session calls %d; want 401 session_replaced before any session lookup", rec.Code, body, v.sessionCalls.Load())
	}
}

func TestRequireFreshStamp_FreshStamp_CallsNext(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{wantToken: "tok", claims: freshClaims(stampFresh)}
	stamp := &fakeStampValidator{wantPersonID: stampPersonID, wantStamp: stampFresh, fresh: true}
	s := &sentinel{}

	mw := authn.RequireFreshStamp(v, stamp)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))

	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rec.Code)
	}
	if !s.called {
		t.Fatal("next did not run on fresh stamp")
	}
	if calls := stamp.calls.Load(); calls != 1 {
		t.Fatalf("validator calls: got %d want 1", calls)
	}
}

func TestRequireFreshStamp_StaleStamp_Returns401StaleToken(t *testing.T) {
	t.Parallel()
	// Token still carries stampFresh, but the validator (= source of
	// truth) reports false → token was issued before a credential
	// rotation that has since happened. SPA should re-login.
	v := &fakeVerifier{wantToken: "tok", claims: freshClaims(stampFresh)}
	stamp := &fakeStampValidator{fresh: false}
	s := &sentinel{}

	mw := authn.RequireFreshStamp(v, stamp)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401", rec.Code)
	}
	if s.called {
		t.Fatal("next ran despite stale stamp")
	}
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(body), `"stale_token"`) {
		t.Fatalf("body: got %q want stale_token error code", string(body))
	}
	// Per RFC 6750 §3 — every 401 must carry the WWW-Authenticate
	// Bearer challenge (inherited from RequireAuth's writeError).
	if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
		t.Fatalf("WWW-Authenticate: got %q want Bearer challenge", got)
	}
}

func TestRequireFreshStamp_ValidatorError_Returns401Unauthenticated(t *testing.T) {
	t.Parallel()
	// Repo / cache transport failure. Per security.md "fail closed":
	// generic 401 with the same code as a verify failure so an attacker
	// can't probe internal-error vs. real-stale via response
	// differentiation.
	v := &fakeVerifier{wantToken: "tok", claims: freshClaims(stampFresh)}
	stamp := &fakeStampValidator{err: errors.New("postgres: connection refused")}
	s := &sentinel{}

	mw := authn.RequireFreshStamp(v, stamp)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401", rec.Code)
	}
	if s.called {
		t.Fatal("next ran despite validator error")
	}
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(body), `"unauthenticated"`) {
		t.Fatalf("body: got %q want unauthenticated error code", string(body))
	}
	if strings.Contains(string(body), "stale_token") {
		t.Fatalf("body: got %q — must not surface stale_token on internal error (security.md fail-closed)", string(body))
	}
}

func TestRequireFreshStamp_NoBearer_Returns401(t *testing.T) {
	t.Parallel()
	// Missing Authorization header → RequireAuth short-circuits before
	// the stamp check ever runs. Validator must NOT be called.
	v := &fakeVerifier{}
	stamp := &fakeStampValidator{fresh: true}
	s := &sentinel{}

	mw := authn.RequireFreshStamp(v, stamp)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, ""))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401", rec.Code)
	}
	if s.called {
		t.Fatal("next ran despite missing bearer")
	}
	if calls := stamp.calls.Load(); calls != 0 {
		t.Fatalf("validator calls on missing bearer: got %d want 0 (RequireAuth not gating)", calls)
	}
}

func TestRequireFreshStamp_VerifierFails_Returns401_NoValidatorCall(t *testing.T) {
	t.Parallel()
	// Invalid JWT → RequireAuth short-circuits; stamp validator never
	// queried. Asserts the gating order: signature first, stamp second.
	v := &fakeVerifier{err: jwt.ErrInvalidToken}
	stamp := &fakeStampValidator{fresh: true}
	s := &sentinel{}

	mw := authn.RequireFreshStamp(v, stamp)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer fake.token"))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401", rec.Code)
	}
	if s.called {
		t.Fatal("next ran despite verify failure")
	}
	if calls := stamp.calls.Load(); calls != 0 {
		t.Fatalf("validator calls on verify-failure: got %d want 0", calls)
	}
}

func TestRequireFreshStamp_EmptyStampClaim_Returns401(t *testing.T) {
	t.Parallel()
	// Defense-in-depth: an attacker who crafts/strips the stamp claim
	// (post-compromise of signing key, RFC 8725 §3.1 mitigation lives
	// in jwt.Verify but this is the second layer) gets 401 without
	// the validator ever running.
	cases := []struct {
		name  string
		stamp string
	}{
		{"empty", ""},
		{"whitespace only", "   "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := &fakeVerifier{wantToken: "tok", claims: freshClaims(tc.stamp)}
			stamp := &fakeStampValidator{fresh: true}
			s := &sentinel{}

			mw := authn.RequireFreshStamp(v, stamp)(s.handler())
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status: got %d want 401", rec.Code)
			}
			if s.called {
				t.Fatalf("next ran with empty stamp claim (%q)", tc.stamp)
			}
			if calls := stamp.calls.Load(); calls != 0 {
				t.Fatalf("validator calls on empty stamp: got %d want 0", calls)
			}
		})
	}
}

func TestRequireFreshStamp_EmptySubject_Returns401(t *testing.T) {
	t.Parallel()
	// Same shape as empty stamp — JWT-issuance bug guards.
	c := &jwt.Claims{TenantID: "tenant-test", SecurityStamp: stampFresh}
	c.Subject = ""
	v := &fakeVerifier{wantToken: "tok", claims: c}
	stamp := &fakeStampValidator{fresh: true}
	s := &sentinel{}

	mw := authn.RequireFreshStamp(v, stamp)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401", rec.Code)
	}
	if s.called {
		t.Fatal("next ran with empty Subject")
	}
}

func TestRequireFreshStamp_PanicsOnNilVerifier(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic on nil verifier (wiring bug)")
		}
	}()
	_ = authn.RequireFreshStamp(nil, &fakeStampValidator{}) // arch-test:ignore-err - test fixture setup
}

func TestRequireFreshStamp_PanicsOnNilValidator(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic on nil validator (wiring bug)")
		}
	}()
	_ = authn.RequireFreshStamp(&fakeVerifier{}, nil) // arch-test:ignore-err - test fixture setup
}

// sessionStampValidator is a stamp validator that can also vouch for impersonation sessions.
type sessionStampValidator struct {
	fakeStampValidator
	live         bool
	err          error
	sessionCalls atomic.Int64
	gotSession   string
	gotOperator  string
	gotTenant    tenant.ID
}

func (s *sessionStampValidator) IsSessionLive(_ context.Context, sessionID, operatorID string, tenantID tenant.ID) (bool, error) {
	s.sessionCalls.Add(1)
	s.gotSession, s.gotOperator, s.gotTenant = sessionID, operatorID, tenantID
	return s.live, s.err
}

func impersonationClaims(sub, actSub, session string) *jwt.Claims {
	c := freshClaims(stampFresh)
	c.Subject = sub
	c.Act = &jwt.ActClaim{Sub: actSub, SessionID: session, Reason: "a long enough reason"}
	return c
}

func serveWith(t *testing.T, claims *jwt.Claims, validator authn.StampValidator) (*httptest.ResponseRecorder, *sentinel) {
	t.Helper()
	s := &sentinel{}
	mw := authn.RequireFreshStamp(&fakeVerifier{wantToken: "tok", claims: claims}, validator)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
	return rec, s
}

func TestRequireFreshStamp_ImpersonationToken_LiveSessionPassesWithTheTokensOwnIdentity(t *testing.T) {
	t.Parallel()
	v := &sessionStampValidator{fakeStampValidator: fakeStampValidator{fresh: true}, live: true}
	// Served on an ordinary route: with no route pattern an impersonation token is
	// refused (fail closed), which TestRequireFreshStamp_ImpersonationToken_NoRoutePatternIsRefused covers.
	rec, s := serveOnMux(t, "GET /api/v1/users", impersonationClaims(stampPersonID, stampPersonID, "sess-1"), v)
	if rec.Code != http.StatusOK || !s.called {
		t.Fatalf("live session: status %d called %v; want 200 and next to run", rec.Code, s.called)
	}
	if v.gotSession != "sess-1" || v.gotOperator != stampPersonID || v.gotTenant != tenant.ID("tenant-test") {
		t.Fatalf("validator asked about (%q, %q, %q); want the token's session, operator and tenant", v.gotSession, v.gotOperator, v.gotTenant)
	}
}

func TestRequireFreshStamp_ImpersonationToken_DeadSessionIs401StaleToken(t *testing.T) {
	t.Parallel()
	v := &sessionStampValidator{fakeStampValidator: fakeStampValidator{fresh: true}, live: false}
	rec, s := serveWith(t, impersonationClaims(stampPersonID, stampPersonID, "sess-1"), v)
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusUnauthorized || s.called || !strings.Contains(string(body), `"stale_token"`) {
		t.Fatalf("dead session: status %d called %v body %q; want 401 stale_token and no next", rec.Code, s.called, body)
	}
}

func TestRequireFreshStamp_ImpersonationToken_StoreFailureIs401Unauthenticated(t *testing.T) {
	t.Parallel()
	v := &sessionStampValidator{fakeStampValidator: fakeStampValidator{fresh: true}, err: errors.New("store down")}
	rec, s := serveWith(t, impersonationClaims(stampPersonID, stampPersonID, "sess-1"), v)
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusUnauthorized || s.called || !strings.Contains(string(body), `"unauthenticated"`) {
		t.Fatalf("store failure: status %d called %v body %q; want 401 unauthenticated", rec.Code, s.called, body)
	}
}

func TestRequireFreshStamp_ImpersonationToken_FailsClosedWhenTheValidatorCannotVouch(t *testing.T) {
	t.Parallel()
	rec, s := serveWith(t, impersonationClaims(stampPersonID, stampPersonID, "sess-1"), &fakeStampValidator{fresh: true})
	if rec.Code != http.StatusUnauthorized || s.called {
		t.Fatalf("validator without session support: status %d called %v; want 401 and no next", rec.Code, s.called)
	}
}

func TestRequireFreshStamp_ImpersonationToken_ActorMustBeTheSubjectAndNamedSession(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]*jwt.Claims{
		"act.sub is another person": impersonationClaims(stampPersonID, "someone-else", "sess-1"),
		"no session id":             impersonationClaims(stampPersonID, stampPersonID, ""),
		"no act.sub":                impersonationClaims(stampPersonID, "", "sess-1"),
	} {
		v := &sessionStampValidator{fakeStampValidator: fakeStampValidator{fresh: true}, live: true}
		rec, s := serveWith(t, c, v)
		if rec.Code != http.StatusUnauthorized || s.called {
			t.Errorf("%s: status %d called %v; want 401", name, rec.Code, s.called)
		}
		if v.sessionCalls.Load() != 0 {
			t.Errorf("%s: the store was asked about a session the token does not name", name)
		}
	}
}

func TestRequireFreshStamp_OrdinaryTokenNeverAsksAboutSessions(t *testing.T) {
	t.Parallel()
	v := &sessionStampValidator{fakeStampValidator: fakeStampValidator{fresh: true}}
	rec, s := serveWith(t, freshClaims(stampFresh), v)
	if rec.Code != http.StatusOK || !s.called {
		t.Fatalf("ordinary token: status %d called %v", rec.Code, s.called)
	}
	if v.sessionCalls.Load() != 0 {
		t.Fatalf("an ordinary token cost %d session lookups; want 0", v.sessionCalls.Load())
	}
}

func TestRequireFreshStamp_ImpersonationToken_StaleOperatorStampStillWinsFirst(t *testing.T) {
	t.Parallel()
	v := &sessionStampValidator{fakeStampValidator: fakeStampValidator{fresh: false}, live: true}
	rec, _ := serveWith(t, impersonationClaims(stampPersonID, stampPersonID, "sess-1"), v)
	if rec.Code != http.StatusUnauthorized || v.sessionCalls.Load() != 0 {
		t.Fatalf("stale operator stamp: status %d session calls %d; want 401 before any session lookup", rec.Code, v.sessionCalls.Load())
	}
}

// endingValidator remembers which sessions it was asked to end, and why.
type endingValidator struct {
	sessionStampValidator
	ended []string
}

func (e *endingValidator) EndSession(_ context.Context, sessionID string, why impersonation.EndReason) {
	e.ended = append(e.ended, sessionID+" "+string(why))
}

// Review AUD N-2: an impersonation token found dead because its operator's stamp rotated or the
// operator signed in elsewhere ends its session there and then, with the reason; a token refused for
// any other cause, and an ordinary token, end nothing.
func TestRequireFreshStamp_ImpersonationToken_ADeadOperatorEndsTheSession(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		claims          *jwt.Claims
		fresh, replaced bool
		err             error
		want            []string
	}{
		"stamp rotated":       {claims: impersonationClaims(stampPersonID, stampPersonID, "sess-1"), want: []string{"sess-1 stamp_rotated"}},
		"signed in elsewhere": {claims: impersonationClaims(stampPersonID, stampPersonID, "sess-1"), fresh: true, replaced: true, want: []string{"sess-1 signed_in_elsewhere"}},
		"lookup failed":       {claims: impersonationClaims(stampPersonID, stampPersonID, "sess-1"), err: errors.New("down")},
		"ordinary token":      {claims: freshClaims(stampFresh)},
	} {
		v := &endingValidator{}
		v.fresh, v.replaced, v.fakeStampValidator.err, v.live = tc.fresh, tc.replaced, tc.err, true
		rec, s := serveWith(t, tc.claims, v)
		if rec.Code != http.StatusUnauthorized || s.called {
			t.Errorf("%s: status %d called %v; want 401", name, rec.Code, s.called)
		}
		if !slices.Equal(v.ended, tc.want) {
			t.Errorf("%s: ended %v, want %v", name, v.ended, tc.want)
		}
	}
}

func (*sessionStampValidator) EndSession(context.Context, string, impersonation.EndReason) {}
