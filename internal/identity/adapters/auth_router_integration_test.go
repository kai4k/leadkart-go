//go:build integration

// arch-test:no-timeout-needed — the per-test clone database; pgxpool timeouts and
//   the package-level test timeout bound execution.
//
//
// SQL-CONTRACT COVERAGE (ADR 0062): the sign-in lookups of AuthRouterPG (ADR 0079) — the person by
// email with every CURRENT membership and its login (one round trip, LEFT JOINs, ordered by the
// company's name case-insensitively then the membership id; ADR 0079 amendment), the Active
// companies with their logins' stamps by person id, and the person with no current membership as
// one row without a company.

package adapters_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// seedNamedTenant adds a company named name in status (active or suspended).
func seedNamedTenant(t *testing.T, repo *adapters.TenantRepository, name string, status tenant.Status) *tenant.Tenant {
	t.Helper()
	full := ids.NewV7().String()
	s, err := slug.New("signin-" + full[len(full)-8:])
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := email.New("admin@example.test")
	tn, err := tenant.New(tenancy.ID(ids.NewV7().String()), s, name+" Pvt Ltd", name, addr, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := tn.Activate(testNow); err != nil {
		t.Fatal(err)
	}
	if status == tenant.StatusSuspended {
		if err := tn.Suspend("unpaid", testNow); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Add(t.Context(), tn); err != nil {
		t.Fatalf("add tenant: %v", err)
	}
	return tn
}

func TestResolveByEmail_EveryCurrentMembershipWithItsLogin(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	tenants := adapters.NewTenantRepository(pool, tx)
	persons := adapters.NewPersonRepository(pool, tx)
	memberships := adapters.NewMembershipRepository(pool, tx)
	router := adapters.NewAuthRouterPG(pool, tx)

	zeta := seedNamedTenant(t, tenants, "Zeta Pharma", tenant.StatusActive)
	alpha := seedNamedTenant(t, tenants, "alpha labs", tenant.StatusSuspended)
	off := seedNamedTenant(t, tenants, "Middle Co", tenant.StatusActive)
	p := seedPerson(t, persons, "several-"+ids.NewV7().String()+"@example.test")
	add := func(tn *tenant.Tenant) *membership.Membership {
		m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
		if err != nil {
			t.Fatal(err)
		}
		if err := memberships.Add(tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String())), m); err != nil {
			t.Fatalf("add membership in %s: %v", tn.DisplayName(), err)
		}
		return m
	}
	mZeta, mAlpha, mOff := add(zeta), add(alpha), add(off)
	if err := memberships.UpdateByID(tenancy.WithID(t.Context(), tenancy.ID(off.ID().String())), off.ID(), mOff.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.SwitchOff("on leave", testNow)
	}); err != nil {
		t.Fatalf("switch off: %v", err)
	}

	// Zeta's login holds a password; alpha's membership has no login yet (an imported member).
	logins := adapters.NewLoginRepository(pool, tx)
	hash, err := person.NewPasswordHash(strongHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := logins.UpdateByID(t.Context(), login.OwnerOf(mZeta), func(l *login.Login) (bool, error) {
		return true, l.ChangePassword(hash, person.NewSecurityStamp(ids.NewV7()), testNow)
	}); err != nil {
		t.Fatalf("zeta's login: %v", err)
	}
	zetaLogin, err := logins.GetByID(t.Context(), mZeta.ID())
	if err != nil {
		t.Fatal(err)
	}

	got, candidates, err := router.ResolveByEmail(t.Context(), p.Email())
	if err != nil {
		t.Fatalf("ResolveByEmail: %v", err)
	}
	if got.ID() != p.ID() {
		t.Fatalf("person %s, want %s", got.ID(), p.ID())
	}
	// ADR 0079 amendment: every CURRENT membership (the switched-off one included), by name, each
	// with its login.
	if len(candidates) != 3 {
		t.Fatalf("%d candidates %+v, want the three current memberships", len(candidates), candidates)
	}
	first, middle, last := candidates[0], candidates[1], candidates[2]
	if first.Company.MembershipID != mAlpha.ID() || first.Company.TenantID != alpha.ID() || first.Company.DisplayName != "alpha labs" ||
		first.Company.Slug != alpha.Slug().String() || first.Company.TenantStatus != tenant.StatusSuspended || !first.Active ||
		!first.Hash.IsZero() || first.Stamp != "" {
		t.Fatalf("first candidate %+v, want alpha labs (suspended), Active, no login", first)
	}
	if middle.Company.MembershipID != mOff.ID() || middle.Active {
		t.Fatalf("second candidate %+v, want Middle Co, switched off", middle)
	}
	if last.Company.MembershipID != mZeta.ID() || last.Company.DisplayName != "Zeta Pharma" || last.Company.TenantStatus != tenant.StatusActive ||
		!last.Active || last.Hash != hash || last.Stamp != zetaLogin.SecurityStamp().String() || last.MustChangePassword {
		t.Fatalf("third candidate %+v, want Zeta Pharma (active) with its login", last)
	}

	state, err := router.SignInState(t.Context(), p.ID())
	if err != nil {
		t.Fatalf("SignInState: %v", err)
	}
	byID := state.Companies
	if len(byID) != 2 || byID[0].MembershipID != mAlpha.ID() || byID[1].MembershipID != mZeta.ID() || byID[0].TenantStatus != tenant.StatusSuspended {
		t.Fatalf("SignInState companies %+v, want the two Active ones by name", byID)
	}
	if byID[0].Stamp != "" || byID[1].Stamp != zetaLogin.SecurityStamp().String() || state.Opened != 0 {
		t.Fatalf("SignInState stamps %q %q opened %d, want none for alpha, zeta's login's, and no session yet", byID[0].Stamp, byID[1].Stamp, state.Opened)
	}
	// every session the person opens counts, a revoked one included (ADR 0079: a choice is used once)
	families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
	for i := range 2 {
		pair, err := refreshmint.Mint()
		if err != nil {
			t.Fatal(err)
		}
		f, err := refreshtoken.NewFamily(refreshtoken.FamilyID(ids.NewV7().String()), refreshtoken.TokenID(ids.NewV7().String()), p.ID(), zeta.ID(), "unit", pair.Hash, time.Hour, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if err := families.Add(t.Context(), f); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := families.UpdateByID(t.Context(), f.ID(), func(f *refreshtoken.Family) (bool, error) {
				return true, f.Revoke("user-logout", testNow)
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if state, err := router.SignInState(t.Context(), p.ID()); err != nil || state.Opened != 2 {
		t.Fatalf("SignInState after two sessions, one ended: opened %d (%v), want 2", state.Opened, err)
	}
	if n, err := families.CountForPerson(t.Context(), p.ID()); err != nil || n != 2 {
		t.Fatalf("CountForPerson %d (%v), want 2", n, err)
	}
	listed, err := router.ListSignInCompanies(t.Context(), p.ID())
	if err != nil || len(listed) != 2 || listed[0].MembershipID != mAlpha.ID() || listed[1].MembershipID != mZeta.ID() {
		t.Fatalf("ListSignInCompanies %+v (%v), want the same two in the same order", listed, err)
	}
	if none, err := router.ListSignInCompanies(t.Context(), person.ID(ids.NewV7().String())); err != nil || len(none) != 0 {
		t.Fatalf("ListSignInCompanies of nobody: %+v (%v), want none", none, err)
	}
	if _, err := router.SignInState(t.Context(), person.ID(ids.NewV7().String())); !errors.Is(err, person.ErrNotFound) {
		t.Fatalf("SignInState of nobody: %v, want person.ErrNotFound", err)
	}

	// a person with no current membership: found, no company
	lone := seedPerson(t, persons, "lone-"+ids.NewV7().String()+"@example.test")
	gotLone, none, err := router.ResolveByEmail(t.Context(), lone.Email())
	if err != nil || gotLone.ID() != lone.ID() || len(none) != 0 {
		t.Fatalf("a person in no company: %v, %d companies (%v), want found with none", gotLone, len(none), err)
	}
	// an unknown address: not found
	nobody, _ := email.New("nobody-" + ids.NewV7().String() + "@example.test")
	if _, _, err := router.ResolveByEmail(t.Context(), nobody); !errors.Is(err, person.ErrNotFound) {
		t.Fatalf("unknown email: %v, want person.ErrNotFound", err)
	}
}
