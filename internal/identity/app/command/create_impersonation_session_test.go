package command_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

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
				_ = command.NewCreateImpersonationSessionHandler(nil, fakeUoW{}, &sentEvents{}, tenants, issuer, func() time.Time { return testNow }) // arch-test:ignore-err - test fixture setup
			},
		},
		{
			name: "nil tenants",
			fn: func() {
				_ = command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, nil, issuer, func() time.Time { return testNow }) // arch-test:ignore-err - test fixture setup
			},
		},
		{
			name: "nil issuer",
			fn: func() {
				_ = command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, nil, func() time.Time { return testNow }) // arch-test:ignore-err - test fixture setup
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
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, issuer, func() time.Time { return testNow })

	cases := []struct {
		name string
		cmd  command.CreateImpersonationSessionCommand
	}{
		{
			name: "missing operator id",
			cmd: command.CreateImpersonationSessionCommand{
				OperatorSecurityStamp: "stamp",
				OperatorSessionID:     operatorSession,
				TargetTenantID:        tenant.ID("11111111-1111-1111-1111-111111111111"),
				Reason:                "operator-investigating-issue",
			},
		},
		{
			name: "missing security stamp",
			cmd: command.CreateImpersonationSessionCommand{
				OperatorID:     "op-1",
				TargetTenantID: tenant.ID("11111111-1111-1111-1111-111111111111"),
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
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, issuer, func() time.Time { return testNow })

	_, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
		OperatorID:            "op-1",
		OperatorSecurityStamp: "stamp",
		OperatorSessionID:     operatorSession,
		TargetTenantID:        tenant.ID("99999999-9999-9999-9999-999999999999"),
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
			h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, newImpersonationIssuer(t), func() time.Time { return testNow })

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
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, issuer, func() time.Time { return testNow })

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
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, newFakeTenantRepo(), newImpersonationIssuer(t), func() time.Time { return testNow })
	_, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
		OperatorID:            "11111111-1111-1111-1111-111111111111",
		OperatorSecurityStamp: "stamp-current",
		TargetTenantID:        tenant.ID("0190a000-0000-7000-8000-0000000000e1"),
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
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, &sentEvents{}, tenants, newImpersonationIssuer(t), func() time.Time { return testNow })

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
