package command_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"strings"
	"testing"
	"time"
)

// G2o B1: LeadKart staff never impersonate inside LeadKart's own tenant; they act there directly.
func TestCreateImpersonationSession_RefusesThePlatformTenant(t *testing.T) {
	t.Parallel()
	tenants := newFakeTenantRepo()
	s, err := slug.New(tenancy.PlatformSlug)
	if err != nil {
		t.Fatalf("slug.New: %v", err)
	}
	addr, _ := email.New("owner@leadkart.test")
	tn, err := tenant.New(tenancy.ID("22222222-2222-2222-2222-222222222222"), s, "LeadKart", "LeadKart", addr, testNow)
	if err != nil {
		t.Fatalf("tenant.New: %v", err)
	}
	if err := tn.Activate(testNow); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	_ = tenants.Add(t.Context(), tn) // arch-test:ignore-err - test fixture setup
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, newImpersonationIssuer(t), func() time.Time { return testNow }, testNewSessionID)

	res, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
		OperatorID:            "11111111-1111-1111-1111-111111111111",
		OperatorSecurityStamp: "stamp-current",
		OperatorSessionID:     operatorSession,
		TargetTenantID:        tn.ID(),
		Reason:                "investigate-stuck-onboarding-ticket",
		Duration:              30 * time.Minute,
	})
	if !errors.Is(err, command.ErrImpersonationInvalid) {
		t.Fatalf("err = %v, want ErrImpersonationInvalid", err)
	}
	if res.AccessToken != "" || res.SessionID != "" {
		t.Fatalf("a refused session minted %+v", res)
	}
}

// impSigningKey is the deterministic HS256 secret for impersonation tests
// (32+ bytes per RFC 7518 §3.2).
var impSigningKey = jwt.SigningKey{
	KeyID:  "imp-test-key",
	Secret: []byte("test-secret-bytes-test-secret-bytes-32+"),
}

func newImpersonationIssuer(t *testing.T) *jwt.Issuer {
	t.Helper()
	iss, err := jwt.NewIssuer(impSigningKey, nil, func() time.Time { return testNow })
	if err != nil {
		t.Fatalf("jwt.NewIssuer: %v", err)
	}
	return iss
}

// TestNewCreateImpersonationSessionHandler_PanicsOnNilDeps — store, tenants, and
// issuer are required; only now is optional (nil → time.Now).
func TestNewCreateImpersonationSessionHandler_PanicsOnNilDeps(t *testing.T) {
	t.Parallel()
	tenants := newFakeTenantRepo()
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	issuer := newImpersonationIssuer(t)

	cases := []struct {
		name string
		fn   func()
	}{
		{
			name: "nil store",
			fn: func() {
				_ = command.NewCreateImpersonationSessionHandler(nil, fakeUoW{}, &sentEvents{}, tenants, issuer, func() time.Time { return testNow }, testNewSessionID) // arch-test:ignore-err - test fixture setup
			},
		},
		{
			name: "nil tenants",
			fn: func() {
				_ = command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, nil, issuer, func() time.Time { return testNow }, testNewSessionID) // arch-test:ignore-err - test fixture setup
			},
		},
		{
			name: "nil issuer",
			fn: func() {
				_ = command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, nil, func() time.Time { return testNow }, testNewSessionID) // arch-test:ignore-err - test fixture setup
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if r := recover(); r == nil {
					t.Error("expected panic on nil dep")
				}
			}()
			c.fn()
		})
	}
}

// TestCreateImpersonationSession_RejectsMissingInputs — operator id, security
// stamp, and target tenant id are all mandatory (rejected before any store call).
func TestCreateImpersonationSession_RejectsMissingInputs(t *testing.T) {
	t.Parallel()
	tenants := newFakeTenantRepo()
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	issuer := newImpersonationIssuer(t)
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, issuer, func() time.Time { return testNow }, testNewSessionID)

	cases := []struct {
		name string
		cmd  command.CreateImpersonationSessionCommand
	}{
		{
			name: "missing operator id",
			cmd: command.CreateImpersonationSessionCommand{
				OperatorSecurityStamp: "stamp",
				OperatorSessionID:     operatorSession,
				TargetTenantID:        tenancy.ID("11111111-1111-1111-1111-111111111111"),
				Reason:                "operator-investigating-issue",
			},
		},
		{
			name: "missing security stamp",
			cmd: command.CreateImpersonationSessionCommand{
				OperatorID:     "op-1",
				TargetTenantID: tenancy.ID("11111111-1111-1111-1111-111111111111"),
				Reason:         "operator-investigating-issue",
			},
		},
		{
			name: "missing target tenant",
			cmd: command.CreateImpersonationSessionCommand{
				OperatorID:            "op-1",
				OperatorSecurityStamp: "stamp",
				OperatorSessionID:     operatorSession,
				Reason:                "operator-investigating-issue",
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := h.Handle(t.Context(), c.cmd)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

// TestCreateImpersonationSession_TargetTenantNotFound_ReturnsErrImpersonationTargetMissing
// — the resolve-target gate fires before the session is created; the typed
// sentinel maps to 404.
func TestCreateImpersonationSession_TargetTenantNotFound_ReturnsErrImpersonationTargetMissing(t *testing.T) {
	t.Parallel()
	tenants := newFakeTenantRepo() // empty — no tenant seeded
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	issuer := newImpersonationIssuer(t)
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, issuer, func() time.Time { return testNow }, testNewSessionID)

	_, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
		OperatorID:            "op-1",
		OperatorSecurityStamp: "stamp",
		OperatorSessionID:     operatorSession,
		TargetTenantID:        tenancy.ID("99999999-9999-9999-9999-999999999999"),
		Reason:                "operator-investigating-issue",
	})
	if !errors.Is(err, command.ErrImpersonationTargetMissing) {
		t.Fatalf("err = %v, want ErrImpersonationTargetMissing", err)
	}
}

// Review G2b M3: an impersonation token writes into the company with tenant-admin
// authority, so a company that is not active (suspended, or pending) is refused, like an
// operator's X-Tenant-Id write. Nothing is persisted and no token is minted.
func TestCreateImpersonationSession_RefusesACompanyThatIsNotActive(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"pending", "suspended"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			tenants := newFakeTenantRepo()
			tn := newTenant(t) // registered: pending
			if status == "suspended" {
				if err := tn.Activate(testNow); err != nil {
					t.Fatalf("Activate: %v", err)
				}
				if err := tn.Suspend("billing overdue", testNow); err != nil {
					t.Fatalf("Suspend: %v", err)
				}
			}
			_ = tenants.Add(t.Context(), tn) // arch-test:ignore-err - test fixture setup
			store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
			h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, newImpersonationIssuer(t), func() time.Time { return testNow }, testNewSessionID)

			res, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
				OperatorID:            "11111111-1111-1111-1111-111111111111",
				OperatorSecurityStamp: "stamp-current",
				OperatorSessionID:     operatorSession,
				TargetTenantID:        tn.ID(),
				Reason:                "investigate-stuck-onboarding-ticket",
				Duration:              30 * time.Minute,
			})
			if !errors.Is(err, command.ErrImpersonationTargetNotActive) {
				t.Fatalf("err = %v, want ErrImpersonationTargetNotActive", err)
			}
			if res.AccessToken != "" || res.SessionID != "" {
				t.Fatalf("a refused session minted %+v", res)
			}
		})
	}
}

// TestCreateImpersonationSession_HappyPath_MintsScopedToken — persists the
// session + mints a DOWNGRADED scoped JWT (is_platform/is_super_user=false) per
// ADR 0045.
func TestCreateImpersonationSession_HappyPath_MintsScopedToken(t *testing.T) {
	t.Parallel()
	tenants := newFakeTenantRepo()
	tn := newTenant(t)
	if err := tn.Activate(testNow); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	_ = tenants.Add(t.Context(), tn) // arch-test:ignore-err - test fixture setup

	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	issuer := newImpersonationIssuer(t)
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, issuer, func() time.Time { return testNow }, testNewSessionID)

	res, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
		OperatorID:            "11111111-1111-1111-1111-111111111111",
		OperatorSecurityStamp: "stamp-current",
		OperatorSessionID:     operatorSession,
		TargetTenantID:        tn.ID(),
		Reason:                "investigate-stuck-onboarding-ticket",
		Duration:              30 * time.Minute,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.SessionID == "" {
		t.Error("SessionID empty — store.Put should have persisted a session")
	}
	if res.AccessToken == "" {
		t.Error("AccessToken empty — issuer.Issue should have minted a token")
	}
	// Compact JWS — three dot-separated segments.
	if got := strings.Count(res.AccessToken, "."); got != 2 {
		t.Errorf("AccessToken dot count = %d, want 2 (header.payload.signature)", got)
	}
	if !res.AccessTokenExpiresAtUTC.Equal(res.ExpiresAtUTC) {
		t.Errorf("AccessTokenExpiresAtUTC = %v, want equal to ExpiresAtUTC %v", res.AccessTokenExpiresAtUTC, res.ExpiresAtUTC)
	}

	// Lock the downgraded-scope invariant.
	claims, err := issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("issuer.Verify: %v", err)
	}
	if claims.IsPlatform {
		t.Error("scoped impersonation token has is_platform=true — must be downgraded per ADR 0045")
	}
	if claims.IsSuperUser {
		t.Error("scoped impersonation token has is_super_user=true — must be downgraded per ADR 0045")
	}
	if !claims.IsImpersonation() {
		t.Error("scoped impersonation token missing act claim — required per RFC 8693 §4.1")
	}
	// One device at a time: the scoped token lives inside the operator's own device
	// session and dies with it.
	if claims.FamilyID != operatorSession {
		t.Errorf("family_id = %q, want the operator's session %q", claims.FamilyID, operatorSession)
	}
}

// operatorSession is the family_id of the operator's own (device) session.
const operatorSession = "0190a000-0000-7000-8000-0000000000f1"

// A session cannot be opened without naming the operator's device session: the scoped
// token would belong to no device and outlive the operator's sign-out elsewhere.
func TestCreateImpersonationSession_RequiresTheOperatorsSession(t *testing.T) {
	t.Parallel()
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, newFakeTenantRepo(), newImpersonationIssuer(t), func() time.Time { return testNow }, testNewSessionID)
	_, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
		OperatorID:            "11111111-1111-1111-1111-111111111111",
		OperatorSecurityStamp: "stamp-current",
		TargetTenantID:        tenancy.ID("0190a000-0000-7000-8000-0000000000e1"),
		Reason:                "investigate-stuck-onboarding-ticket",
	})
	if err == nil || !strings.Contains(err.Error(), "session") {
		t.Fatalf("err = %v, want the operator session required", err)
	}
}

// TestCreateImpersonationSession_ResultNamesTheTenant — the web names the company
// in its banner; the result carries the target tenant's display name.
func TestCreateImpersonationSession_ResultNamesTheTenant(t *testing.T) {
	t.Parallel()
	tenants := newFakeTenantRepo()
	tn := newTenant(t)
	if err := tn.Activate(testNow); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	_ = tenants.Add(t.Context(), tn) // arch-test:ignore-err - test fixture setup
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, newImpersonationIssuer(t), func() time.Time { return testNow }, testNewSessionID)

	res, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
		OperatorID:            "11111111-1111-1111-1111-111111111111",
		OperatorSecurityStamp: "stamp-current",
		OperatorSessionID:     operatorSession,
		TargetTenantID:        tn.ID(),
		Reason:                "investigate-stuck-onboarding-ticket",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.TenantDisplayName != tn.DisplayName() || res.TenantDisplayName == "" {
		t.Errorf("TenantDisplayName = %q, want %q", res.TenantDisplayName, tn.DisplayName())
	}
}

// end_impersonation_test.go — handler-unit tests for the
// EndImpersonationSessionHandler. Covers every branch of
// impersonation.go::EndImpersonationSessionHandler.Handle per ADR
// 0062 §6 (handler-unit MANY).
//
// Sibling to create_impersonation_session_test.go which covers the
// CreateImpersonationSessionHandler. Kept in a separate file so the
// two handlers' test surfaces stay independently navigable + the
// shared impSigningKey + newImpersonationIssuer helpers (defined in
// create_impersonation_session_test.go) can be reused without
// duplication.
//
// Wired against identitytest.ImpersonationMemoryStore (the canonical
// in-process impersonation.Store impl) + an inline error-injecting
// decorator for the lookup/delete infra-error branches.

// impStoreWithErr wraps identitytest.ImpersonationMemoryStore with
// error-injection seams for the Get + Delete infra-error branches.
// Scoped to this file (per coordination warning — no shared
// fakes).
type impStoreWithErr struct {
	*identitytest.ImpersonationMemoryStore
	getErr    error
	deleteErr error
}

func (s *impStoreWithErr) GetByID(ctx context.Context, id string) (impersonation.Session, error) {
	if s.getErr != nil {
		return impersonation.Session{}, s.getErr
	}
	return s.ImpersonationMemoryStore.GetByID(ctx, id)
}

// Remove is the end's removal (review AUD N-2: an atomic take, so two concurrent ends write one event).
func (s *impStoreWithErr) Remove(ctx context.Context, id string, reason impersonation.EndReason) (impersonation.Session, error) {
	if s.deleteErr != nil {
		return impersonation.Session{}, s.deleteErr
	}
	return s.ImpersonationMemoryStore.Remove(ctx, id, reason)
}

// seedSession persists a fresh session for the supplied operator
// into the in-memory store + returns the session ID.
func seedSession(t *testing.T, store impersonation.Store, operatorID string) string {
	t.Helper()
	sess, err := impersonation.NewSession(ids.NewV7().String(),
		operatorID,
		"22222222-2222-2222-2222-222222222222", // target tenant
		"investigate-customer-issue-ticket-1234",
		30*time.Minute,
		testNow,
	)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatalf("Put: %v", err)
	}
	return sess.ID()
}

// TestEndImpersonationSession_HappyPath_DeletesSession covers the
// success branch: session exists + owned by caller → deleted from
// the store.
func TestEndImpersonationSession_HappyPath_DeletesSession(t *testing.T) {
	t.Parallel()
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	const operatorID = "11111111-1111-1111-1111-111111111111"
	sessionID := seedSession(t, store, operatorID)
	h := command.NewEndImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, func() time.Time { return testNow })

	if _, err := h.Handle(t.Context(), command.EndImpersonationSessionCommand{
		OperatorID: operatorID,
		SessionID:  sessionID,
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	// State assertion: session no longer in store.
	if _, err := store.GetByID(t.Context(), sessionID); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("Get post-delete: got %v, want ErrSessionNotFound", err)
	}
}

// TestEndImpersonationSession_RejectsMissingInputs is the input
// validation table for the two mandatory fields (OperatorID +
// SessionID). Each rejection fires BEFORE any store call.
func TestEndImpersonationSession_RejectsMissingInputs(t *testing.T) {
	t.Parallel()
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	h := command.NewEndImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, func() time.Time { return testNow })

	cases := []struct {
		name string
		cmd  command.EndImpersonationSessionCommand
	}{
		{
			name: "missing operator id",
			cmd: command.EndImpersonationSessionCommand{
				SessionID: "11111111-1111-1111-1111-111111111111",
			},
		},
		{
			name: "missing session id",
			cmd: command.EndImpersonationSessionCommand{
				OperatorID: "11111111-1111-1111-1111-111111111111",
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := h.Handle(t.Context(), c.cmd)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

// TestEndImpersonationSession_SessionNotFound_IdempotentNil covers
// the ErrSessionNotFound branch — handler is idempotent (already-
// deleted session returns nil).
func TestEndImpersonationSession_SessionNotFound_IdempotentNil(t *testing.T) {
	t.Parallel()
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	h := command.NewEndImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, func() time.Time { return testNow })

	_, err := h.Handle(t.Context(), command.EndImpersonationSessionCommand{
		OperatorID: "11111111-1111-1111-1111-111111111111",
		SessionID:  "deadbeef-dead-beef-dead-beefdeadbeef",
	})
	if err != nil {
		t.Fatalf("Handle: got %v, want nil (idempotent)", err)
	}
}

// TestEndImpersonationSession_LookupError_Wrapped covers the
// non-ErrSessionNotFound branch on store.Get — a real infra error
// surfaces as a wrapped "end_impersonation_session: lookup" error.
func TestEndImpersonationSession_LookupError_Wrapped(t *testing.T) {
	t.Parallel()
	store := &impStoreWithErr{
		ImpersonationMemoryStore: identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow }),
		getErr:                   errors.New("redis: connection refused"),
	}
	h := command.NewEndImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, func() time.Time { return testNow })

	_, err := h.Handle(t.Context(), command.EndImpersonationSessionCommand{
		OperatorID: "11111111-1111-1111-1111-111111111111",
		SessionID:  "any-session-id",
	})
	if err == nil {
		t.Fatal("expected wrapped lookup error, got nil")
	}
	if !errors.Is(err, store.getErr) {
		t.Errorf("got %v, want chain containing %v", err, store.getErr)
	}
	if !strings.Contains(err.Error(), "lookup") {
		t.Errorf("err msg %q missing 'lookup' prefix", err.Error())
	}
}

// TestEndImpersonationSession_DifferentOperator_IdempotentNil covers
// the cross-operator collapse branch: an operator attempting to
// delete a session that exists but belongs to a different operator
// gets nil (NOT 403/404 distinguishable). Enumeration-safety
// per security.md.
//
// State assertion: the session is STILL in the store after the
// rejected delete — proves the cross-operator path doesn't trip
// store.Delete.
func TestEndImpersonationSession_DifferentOperator_IdempotentNil(t *testing.T) {
	t.Parallel()
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	const realOwner = "11111111-1111-1111-1111-111111111111"
	const otherOp = "22222222-2222-2222-2222-222222222222"
	sessionID := seedSession(t, store, realOwner)
	h := command.NewEndImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, func() time.Time { return testNow })

	_, err := h.Handle(t.Context(), command.EndImpersonationSessionCommand{
		OperatorID: otherOp,
		SessionID:  sessionID,
	})
	if err != nil {
		t.Fatalf("Handle: got %v, want nil (cross-operator collapses to idempotent)", err)
	}
	// State assertion: session still present — the delete was NOT executed.
	if _, getErr := store.GetByID(t.Context(), sessionID); getErr != nil {
		t.Fatalf("Get post-attempted-cross-delete: got %v, want session still present", getErr)
	}
}

// TestEndImpersonationSession_DeleteError_Wrapped covers the
// store.Delete error branch — infra error surfaces as
// "end_impersonation_session: delete: <wrapped>".
func TestEndImpersonationSession_DeleteError_Wrapped(t *testing.T) {
	t.Parallel()
	store := &impStoreWithErr{
		ImpersonationMemoryStore: identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow }),
	}
	const operatorID = "11111111-1111-1111-1111-111111111111"
	sessionID := seedSession(t, store.ImpersonationMemoryStore, operatorID)
	store.deleteErr = errors.New("redis: TTL expired between get + delete")
	h := command.NewEndImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, func() time.Time { return testNow })

	_, err := h.Handle(t.Context(), command.EndImpersonationSessionCommand{
		OperatorID: operatorID,
		SessionID:  sessionID,
	})
	if err == nil {
		t.Fatal("expected wrapped Delete error, got nil")
	}
	if !errors.Is(err, store.deleteErr) {
		t.Errorf("got %v, want chain containing %v", err, store.deleteErr)
	}
	if !strings.Contains(err.Error(), "delete") {
		t.Errorf("err msg %q missing 'delete' prefix", err.Error())
	}
}

// TestNewEndImpersonationSessionHandler_PanicsOnNilStore locks the
// wiring contract: store is mandatory at composition time.
func TestNewEndImpersonationSessionHandler_PanicsOnNilStore(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic on nil store")
		}
	}()
	_ = command.NewEndImpersonationSessionHandler(nil, fakeUoW{}, &sentEvents{}, func() time.Time { return testNow }) // arch-test:ignore-err - test fixture setup
}

// failingEvents refuses every event, as an outbox that cannot be written would.
type failingEvents struct{}

func (failingEvents) EnqueueInTx(context.Context, ...integrationevents.Event) error {
	return errors.New("outbox unavailable")
}

const eventsOperator = "11111111-1111-4111-8111-111111111111"

func openTarget(t *testing.T) (*tenanttest.FakeRepository, tenancy.ID) {
	t.Helper()
	tenants := newFakeTenantRepo()
	tn := newTenant(t)
	if err := tn.Activate(testNow); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if err := tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	return tenants, tn.ID()
}

// Review AUD C-1: opening a session writes identity.impersonation_started.v1 (operator, session,
// company, reason, expiry, the operator's Super Admin flag) with the session, and the session token
// carries the flag in its act claim.
func TestCreateImpersonationSession_WritesTheStartEvent(t *testing.T) {
	t.Parallel()
	tenants, targetID := openTarget(t)
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	events := &sentEvents{}
	issuer := newImpersonationIssuer(t)
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, events, tenants, issuer, func() time.Time { return testNow }, testNewSessionID)
	target := targetID.String()
	res, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
		OperatorID: eventsOperator, OperatorSecurityStamp: "stamp", OperatorSessionID: operatorSession,
		TargetTenantID: targetID, Reason: "  investigate ticket 4412  ", Duration: 30 * time.Minute, OperatorIsSuperUser: true,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(events.got) != 1 {
		t.Fatalf("events = %+v, want exactly the start event", events.got)
	}
	got, ok := events.got[0].(integrationevents.ImpersonationStartedV1)
	if !ok || got.SessionID.String() != res.SessionID || got.OperatorPersonID.String() != eventsOperator || got.TargetTenantID.String() != target ||
		got.Reason != "investigate ticket 4412" || !got.OperatorIsSuperUser || !got.ExpiresAtUTC.Equal(res.ExpiresAtUTC) || !got.OccurredAtUTC.Equal(testNow) {
		t.Fatalf("start event = %+v", events.got[0])
	}
	claims, err := issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if claims.IsSuperUser || claims.Act == nil || !claims.Act.SuperUser {
		t.Fatalf("token: is_super_user %v act %+v, want the downgraded token carrying act.su", claims.IsSuperUser, claims.Act)
	}
	// review AUD N-2: the session keeps the flag for an end no request carries (expiry, stamp, sign-in)
	if stored, err := store.GetByID(t.Context(), res.SessionID); err != nil || !stored.OperatorIsSuperUser() {
		t.Fatalf("stored session %+v %v, want it to keep the operator's Super Admin flag", stored, err)
	}
}

// Fail closed: when the start event cannot be written, no session is left and no token leaves.
func TestCreateImpersonationSession_NoStartEventNoSession(t *testing.T) {
	t.Parallel()
	tenants, targetID := openTarget(t)
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, failingEvents{}, tenants, newImpersonationIssuer(t), func() time.Time { return testNow }, testNewSessionID)
	res, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
		OperatorID: eventsOperator, OperatorSecurityStamp: "stamp", OperatorSessionID: operatorSession,
		TargetTenantID: targetID, Reason: "investigate ticket 4412",
	})
	if err == nil || res.AccessToken != "" {
		t.Fatalf("Handle = %+v, %v; want an error and no token", res, err)
	}
	if left, _ := store.ListByOperator(t.Context(), eventsOperator); len(left) != 0 {
		t.Fatalf("sessions left = %d, want none", len(left))
	}
}

// Ending a session writes identity.impersonation_ended.v1 and names the company; an end whose event
// cannot be written fails (the Postgres store rolls the end back with the unit of work, so the session
// stays open: cmd/api TestImpersonationEnd_NoEndEventStaysOpen; the memory store keeps no transaction).
func TestEndImpersonationSession_WritesTheEndEventOrFails(t *testing.T) {
	t.Parallel()
	failingStore := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	failing := command.NewEndImpersonationSessionHandler(failingStore, fakeUoW{}, failingEvents{}, func() time.Time { return testNow })
	if _, err := failing.Handle(t.Context(), command.EndImpersonationSessionCommand{OperatorID: eventsOperator, SessionID: seedSession(t, failingStore, eventsOperator)}); err == nil {
		t.Fatal("ended with no event")
	}

	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	sessionID := seedSession(t, store, eventsOperator)
	events := &sentEvents{}
	h := command.NewEndImpersonationSessionHandler(store, fakeUoW{}, events, func() time.Time { return testNow.Add(time.Minute) })
	res, err := h.Handle(t.Context(), command.EndImpersonationSessionCommand{OperatorID: eventsOperator, SessionID: sessionID, OperatorIsSuperUser: true})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !res.Ended || res.TargetTenantID != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("result = %+v, want ended in the seeded company", res)
	}
	if _, err := store.GetByID(t.Context(), sessionID); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("the session is still open: %v", err)
	}
	if len(events.got) != 1 {
		t.Fatalf("events = %+v, want exactly the end event", events.got)
	}
	got, ok := events.got[0].(integrationevents.ImpersonationEndedV1)
	if !ok || got.SessionID.String() != sessionID || got.OperatorPersonID.String() != eventsOperator ||
		got.TargetTenantID.String() != res.TargetTenantID || got.Reason != "investigate-customer-issue-ticket-1234" ||
		got.EndReason != string(impersonation.EndedByOperator) || !got.OperatorIsSuperUser || !got.OccurredAtUTC.Equal(testNow.Add(time.Minute)) {
		t.Fatalf("end event = %+v", events.got[0])
	}

	// nothing of the caller's to end: no event, not ended
	events.got = nil
	if res, err := h.Handle(t.Context(), command.EndImpersonationSessionCommand{OperatorID: eventsOperator, SessionID: sessionID}); err != nil || res.Ended || len(events.got) != 0 {
		t.Fatalf("second end = %+v %v events %d, want a no-op", res, err, len(events.got))
	}
}

// committedButLost is a unit of work whose commit outcome is unknown: the work ran (the event is in
// the transaction) and the commit answered an error, as a lost connection after COMMIT would.
type committedButLost struct{}

func (committedButLost) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	if err := fn(ctx); err != nil {
		return err
	}
	return errors.New("commit: connection reset")
}

// Review AUD N-2: once the end event is in the transaction, an error from the commit may mean it was
// committed: the trail may already say "ended", so the session stays ended (the safe direction), it is
// never put back.
func TestEndImpersonationSession_AnAmbiguousCommitLeavesTheSessionEnded(t *testing.T) {
	t.Parallel()
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	sessionID := seedSession(t, store, eventsOperator)
	h := command.NewEndImpersonationSessionHandler(store, committedButLost{}, &sentEvents{}, func() time.Time { return testNow })
	if _, err := h.Handle(t.Context(), command.EndImpersonationSessionCommand{OperatorID: eventsOperator, SessionID: sessionID}); err == nil {
		t.Fatal("an unknown commit outcome answered success")
	}
	if _, err := store.GetByID(t.Context(), sessionID); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("the session was put back after its end event may have committed: %v", err)
	}
}

// Review AUD N-2, sec1 I3: a session the process ends itself (expired, the operator's stamp rotated,
// the operator signed in elsewhere) is taken out of the store and leaves identity.impersonation_ended.v1
// with that reason and the operator's super flag in one unit of work; a session already ended ends no
// second time.
func TestImpersonationEnder_EndsTheSessionAndWritesItsEndEvent(t *testing.T) {
	t.Parallel()
	for _, why := range []impersonation.EndReason{impersonation.EndExpired, impersonation.EndStampRotated, impersonation.EndSignedInElsewhere} {
		store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
		sess, err := impersonation.NewSession(ids.NewV7().String(), eventsOperator, "22222222-2222-2222-2222-222222222222", "investigate-customer-issue-ticket-1234",
			30*time.Minute, testNow)
		if err != nil {
			t.Fatalf("NewSession: %v", err)
		}
		sess = sess.WithOperatorSuperUser(true)
		if err := store.Add(t.Context(), sess); err != nil {
			t.Fatal(err)
		}
		events := &sentEvents{}
		ender := command.NewImpersonationEnder(fakeUoW{}, store, events, func() time.Time { return testNow.Add(time.Hour) })
		ended, err := ender.End(t.Context(), sess.ID(), why)
		if err != nil || !ended {
			t.Fatalf("End(%s) = %v, %v", why, ended, err)
		}
		got, ok := events.got[0].(integrationevents.ImpersonationEndedV1)
		if len(events.got) != 1 || !ok || got.SessionID.String() != sess.ID() || got.EndReason != string(why) || !got.OperatorIsSuperUser ||
			got.Reason != sess.Reason() || !got.OccurredAtUTC.Equal(testNow.Add(time.Hour)) {
			t.Fatalf("%s: events = %+v", why, events.got)
		}
		if _, err := store.GetByID(t.Context(), sess.ID()); !errors.Is(err, impersonation.ErrSessionNotFound) {
			t.Fatalf("%s: the session is still live: %v", why, err)
		}
		if again, err := ender.End(t.Context(), sess.ID(), why); err != nil || again || len(events.got) != 1 {
			t.Fatalf("%s: a second end = %v, %v, events %d; want nothing", why, again, err, len(events.got))
		}
	}
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	sess, err := impersonation.NewSession(ids.NewV7().String(), eventsOperator, "22222222-2222-2222-2222-222222222222", "investigate-customer-issue-ticket-1234",
		30*time.Minute, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatal(err)
	}
	if _, err := command.NewImpersonationEnder(fakeUoW{}, store, failingEvents{}, func() time.Time { return testNow }).End(t.Context(), sess.ID(), impersonation.EndExpired); err == nil {
		t.Fatal("an end event that could not be written answered success")
	}
}

// Review sec2 test gap: starting an impersonation in required mode needs a step-up in the last five
// minutes: 4:59 ago passes, 5:01 ago is refused.
func TestCreateImpersonationSession_StepUpFreshForFiveMinutes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		ago  time.Duration
		want error
	}{
		{4*time.Minute + 59*time.Second, nil},
		{5*time.Minute + time.Second, command.ErrStepUpRequired},
	} {
		tenants, targetID := openTarget(t)
		store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
		h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, newImpersonationIssuer(t), func() time.Time { return testNow }, testNewSessionID).
			WithStepUp(command.StepUpGate{Factors: mfatest.NewFakeRepository(), Required: true})
		_, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
			OperatorID: eventsOperator, OperatorSecurityStamp: "stamp", OperatorSessionID: operatorSession,
			TargetTenantID: targetID, Reason: "investigate ticket 4412", Duration: 30 * time.Minute,
			OperatorStepUpAt: testNow.Add(-tc.ago),
		})
		if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Fatalf("a step-up %v ago: %v, want %v", tc.ago, err, tc.want)
		}
	}
}
