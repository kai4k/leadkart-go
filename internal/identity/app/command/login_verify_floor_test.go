package command_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ADR 0079, owner ruling 2026-12-14 (supersedes fix round 1 I2's floor of three): every sign-in
// branch, success and failure alike, runs max(1, N) password verifies, N the logins the password
// was tried on; only a branch with no login to try (an unknown email, a person with no password)
// pads with the dummy hash. A login that may not be checked (locked, an over-long password) and a
// terminal person's logins still cost one verify each, so their own loops keep N in step with the
// rest. The counts are literal: the floor is one. The counting verifier sees every call; the
// outcome is not the point here.
func TestLogin_EveryBranchRunsOneVerifyPerLogin(t *testing.T) {
	t.Parallel()
	suspend := func(t *testing.T, w twoCompanies) {
		t.Helper()
		p := w.person
		entry := w.rig.router.byEmail[p.Email()]
		entry.p = person.UnmarshalFromDB(person.Snapshot{
			ID: p.ID(), Email: p.Email(), FirstName: p.FirstName(), LastName: p.LastName(),
			IsActive: true, IsGloballySuspended: true, GlobalSuspensionReason: "fraud review",
			GloballySuspendedAt: testNow, CreatedAt: p.CreatedAt(),
		})
		w.rig.router.byEmail[p.Email()] = entry
	}
	lockB := func(t *testing.T, w twoCompanies) {
		t.Helper()
		failLogin(t, w.rig.logins, w.mB, person.MaxFailedLogins)
	}
	switchOffB := func(t *testing.T, w twoCompanies) {
		t.Helper()
		w.setPassword(t, w.mB, "b-own-password")
		if err := w.rig.memberships.UpdateByID(t.Context(), w.b.ID(), w.mB.ID(), func(m *membership.Membership) (bool, error) {
			return true, m.SwitchOff("on leave", testNow)
		}); err != nil {
			t.Fatal(err)
		}
	}
	joinMore := func(n int) func(*testing.T, twoCompanies) {
		return func(t *testing.T, w twoCompanies) {
			t.Helper()
			for i := range n {
				w.join(t, fmt.Sprintf("more-%d", i), fmt.Sprintf("More %d", i), choicePassword)
			}
		}
	}
	oneLogin := func(t *testing.T, w twoCompanies) {
		t.Helper()
		delete(w.rig.router.more, w.person.Email())
	}
	for _, b := range []struct {
		name     string
		setup    func(*testing.T, twoCompanies)
		email    func(twoCompanies) email.Address
		password string
		want     int
	}{
		{"unknown email", nil, func(twoCompanies) email.Address {
			a, _ := email.New("nobody-floor@flow.test")
			return a
		}, choicePassword, 1},
		{"one login, right password", oneLogin, nil, choicePassword, 1},
		{"one login, wrong password", oneLogin, nil, "wrong", 1},
		{"two logins, right password (a choice)", nil, nil, choicePassword, 2},
		{"two logins, wrong password", nil, nil, "wrong", 2},
		{"only a switched-off login matched", switchOffB, nil, "b-own-password", 2},
		{"two logins, terminal person", suspend, nil, choicePassword, 2},
		{"two logins, one locked (wrong password)", lockB, nil, "wrong", 2},
		{"two logins, over-long password", nil, nil, strings.Repeat("x", tenant.MaxPasswordBytes+1), 2},
		{"five logins, right password", joinMore(3), nil, choicePassword, 5},
		{"five logins, wrong password", joinMore(3), nil, "wrong", 5},
	} {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			w := newTwoCompanies(t)
			if b.setup != nil {
				b.setup(t, w)
			}
			addr := w.person.Email()
			if b.email != nil {
				addr = b.email(w)
			}
			spy := &verifySpy{}
			h := w.rig.handler.WithPasswordVerifier(spy.verify)
			_, _ = h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: b.password, DeviceLabel: "floor"})
			if got := len(spy.snapshot()); got != b.want {
				t.Fatalf("%d verifies, want %d", got, b.want)
			}
		})
	}
}
