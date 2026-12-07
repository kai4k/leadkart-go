package command_test

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// newPersonSuspended is a Person under a global suspension (the operator's ban).
// The credential is intact and the person stays "active": the flag is the only
// thing that says no.
func newPersonSuspended(t *testing.T, plain string) *person.Person {
	t.Helper()
	live := newPersonWithPassword(t, plain)
	return person.UnmarshalFromDB(person.Snapshot{
		ID: live.ID(), Email: live.Email(), FirstName: live.FirstName(), LastName: live.LastName(),
		PasswordHash: live.PasswordHash(), SecurityStamp: live.SecurityStamp(),
		IsActive: true, IsGloballySuspended: true, GlobalSuspensionReason: "fraud review",
		GloballySuspendedAt: testNow, CreatedAt: live.CreatedAt(),
	})
}

// Fix round 13, item 1 + web contract A-2: a globally suspended or deactivated
// person's CORRECT password must not sign them in, and it answers
// ErrAccountSuspended: the password was verified, so naming the state tells a
// stranger nothing (the same rule as ErrTenantSuspended). No family opens and the
// person's own counter never moves.
func TestLogin_TerminalPerson_CorrectPassword_AnswersAccountSuspendedWithoutASession(t *testing.T) {
	t.Parallel()
	const plain = "correct horse battery staple"
	for name, mk := range map[string]func(*testing.T, string) *person.Person{
		"globally suspended": newPersonSuspended,
		"deactivated":        newPersonInactive,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t)
			p := mk(t, plain)
			tn := newTenantWithSlug(t, "acme")
			m := activeMembership(t, p, tn)
			seedLoginCandidate(t, rig, p, m)
			if err := rig.tenants.Add(t.Context(), tn); err != nil {
				t.Fatalf("tenants.Add: %v", err)
			}

			_, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "banned"})
			if !errors.Is(err, command.ErrAccountSuspended) {
				t.Fatalf("%s person, correct password = %v, want ErrAccountSuspended", name, err)
			}
			fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
			if err != nil {
				t.Fatal(err)
			}
			if len(fams) != 0 {
				t.Fatalf("%d refresh families for a %s person, want 0", len(fams), name)
			}
			if p.FailedLoginCount() != 0 {
				t.Fatalf("a %s person's real counter moved to %d", name, p.FailedLoginCount())
			}
		})
	}
}

// A terminal person's WRONG password is still the ordinary refusal: nothing is said
// to someone who does not know the password.
func TestLogin_TerminalPerson_WrongPassword_IsTheOrdinaryRefusal(t *testing.T) {
	t.Parallel()
	for name, mk := range map[string]func(*testing.T, string) *person.Person{
		"globally suspended": newPersonSuspended,
		"deactivated":        newPersonInactive,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := mk(t, "the-real-password")
			h := loginHandlerForFailurePaths(t, routerFor(p, nil), seedPersonRepo(t, p))
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "WRONG-password"})
			if !errors.Is(err, command.ErrInvalidCredentials) || errors.Is(err, command.ErrAccountSuspended) {
				t.Fatalf("%s person, wrong password = %v, want ErrInvalidCredentials only", name, err)
			}
		})
	}
}

// Lifting the suspension restores sign-in (the flag is the only gate).
func TestLogin_SuspensionLifted_SignsInAgain(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)

	const plain = "correct horse battery staple"
	p := newPersonWithPassword(t, plain)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	if err := rig.persons.UpdateByID(t.Context(), p.ID(), func(loaded *person.Person) (bool, error) {
		return true, loaded.GloballySuspend("review", testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "d"}); !errors.Is(err, command.ErrAccountSuspended) {
		t.Fatalf("while suspended: %v, want ErrAccountSuspended", err)
	}
	if err := rig.persons.UpdateByID(t.Context(), p.ID(), func(loaded *person.Person) (bool, error) {
		return true, loaded.LiftGlobalSuspension(testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "d"}); err != nil {
		t.Fatalf("after the lift: %v, want a session", err)
	}
}

// openSession's re-read under the SHARE lock refuses a person who stopped being
// allowed to sign in between the verify and the family insert. One case per
// terminal state, so removing any single term of the predicate fails a test (fix
// round 13: the surviving mutants of the round-12 review). The password was verified,
// so the answer is the one a terminal person's right password gets at the front
// door, ErrAccountSuspended (review RG1-M1; web contract A-2).
func TestLogin_PersonBecomesTerminalBetweenVerifyAndInsert_IsRefused(t *testing.T) {
	t.Parallel()
	for name, becomeTerminal := range map[string]func(t *testing.T, loaded *person.Person) error{
		"globally suspended": func(_ *testing.T, loaded *person.Person) error {
			return loaded.GloballySuspend("fraud", testNow)
		},
		"deactivated": func(t *testing.T, loaded *person.Person) error {
			t.Helper()
			*loaded = *person.UnmarshalFromDB(person.Snapshot{
				ID: loaded.ID(), Email: loaded.Email(), FirstName: loaded.FirstName(), LastName: loaded.LastName(),
				PasswordHash: loaded.PasswordHash(), SecurityStamp: loaded.SecurityStamp(),
				IsActive: false, CreatedAt: loaded.CreatedAt(),
			})
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t)
			const plain = "correct horse battery staple"
			p := newPersonWithPassword(t, plain)
			tn := newTenantWithSlug(t, "acme")
			m := activeMembership(t, p, tn)
			seedLoginCandidate(t, rig, p, m)
			if err := rig.tenants.Add(t.Context(), tn); err != nil {
				t.Fatalf("tenants.Add: %v", err)
			}
			realHash := p.PasswordHash().String()

			var fired atomic.Bool
			h := rig.handler.WithPasswordVerifier(func(password, encoded string) error {
				verr := argon2.Verify(password, encoded)
				if verr == nil && encoded == realHash && fired.CompareAndSwap(false, true) {
					if err := rig.persons.UpdateByID(t.Context(), p.ID(), func(loaded *person.Person) (bool, error) {
						return true, becomeTerminal(t, loaded)
					}); err != nil {
						t.Errorf("state change in the gap: %v", err)
					}
				}
				return verr
			})
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "gap"})
			if !errors.Is(err, command.ErrAccountSuspended) {
				t.Fatalf("%s between verify and insert: %v, want ErrAccountSuspended", name, err)
			}
			fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
			if err != nil {
				t.Fatal(err)
			}
			if len(fams) != 0 {
				t.Fatalf("%d active families after a refused login, want 0", len(fams))
			}
		})
	}
}

// Fix round 13, item 8: the membership and the tenant are re-read INSIDE the
// session transaction (after the person's SHARE lock). A membership deactivated, or
// a tenant suspended, between the resolve and the family insert yields no session.
func TestLogin_MembershipOrTenantChangesBetweenVerifyAndInsert_IsRefused(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(rig wiredLoginRig, m *membership.Membership) error{
		"membership deactivated": func(_ wiredLoginRig, m *membership.Membership) error {
			return m.MarkLeft("offboarded", membership.HandoverPlan{}, testNow)
		},
		"tenant suspended": func(rig wiredLoginRig, _ *membership.Membership) error {
			rig.router.tenantStatus = tenant.StatusSuspended
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t)
			const plain = "correct horse battery staple"
			p := newPersonWithPassword(t, plain)
			tn := newTenantWithSlug(t, "acme")
			m := activeMembership(t, p, tn)
			seedLoginCandidate(t, rig, p, m)
			if err := rig.tenants.Add(t.Context(), tn); err != nil {
				t.Fatalf("tenants.Add: %v", err)
			}
			realHash := p.PasswordHash().String()
			var fired atomic.Bool
			h := rig.handler.WithPasswordVerifier(func(password, encoded string) error {
				verr := argon2.Verify(password, encoded)
				if verr == nil && encoded == realHash && fired.CompareAndSwap(false, true) {
					if err := change(rig, m); err != nil {
						t.Errorf("change in the gap: %v", err)
					}
				}
				return verr
			})
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "gap"})
			// A suspension is named only after the password was verified, which it was.
			want := command.ErrInvalidCredentials
			if name == "tenant suspended" {
				want = command.ErrTenantSuspended
			}
			if !errors.Is(err, want) {
				t.Fatalf("%s between verify and insert: %v, want %v", name, err, want)
			}
			// Review RG1-M1: an ordinary refusal carries the attempt's countdown.
			if errors.Is(want, command.ErrInvalidCredentials) {
				if left, ok := command.AttemptsLeftFromError(err); !ok || left != person.MaxFailedLogins-1 {
					t.Fatalf("tries left = %d (carried %v), want %d", left, ok, person.MaxFailedLogins-1)
				}
			}
			fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
			if err != nil {
				t.Fatal(err)
			}
			if len(fams) != 0 {
				t.Fatalf("%d active families after a refused login, want 0", len(fams))
			}
		})
	}
}
