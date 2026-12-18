package command_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// A device token alone proves nothing about any login (review F7, C1): a browser is known on a login only
// where a sign-in proved that login's own, settled password, and only for as long as that password stands.

// (a) One company's admin sets the person's password there, signs in with it (a full sign-in answers a token
// for a new browser) and guesses at another company's password with each new token. No token is trusted on
// the other company: the guesses count on its login and it locks, as it does with no devices at all.
func TestKnownBrowser_AnAdminOfOneCompanyCannotMintGuessesAtAnother(t *testing.T) {
	t.Parallel()
	for _, wired := range []bool{false, true} {
		t.Run(fmt.Sprintf("devices=%v", wired), func(t *testing.T) {
			t.Parallel()
			w := newTwoCompanies(t)
			if wired {
				w.rig.handler = w.rig.handler.WithDeviceCounts(logintest.NewFakeDeviceCounts())
			}
			w.setPasswordAt(t, w.mB, "b-own-password", settled)
			w.setPassword(t, w.mA, "a-admin-set-pw")
			var tok command.DeviceToken
			for round := range 5 {
				res, err := w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: "a-admin-set-pw", DeviceLabel: "x"})
				if err != nil || res.MembershipID != w.mA.ID() {
					t.Fatalf("round %d: %v", round, err)
				}
				tok = res.DeviceToken
				for i := range person.MaxFailedLogins - 1 {
					_, _ = w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: fmt.Sprintf("guess-%d-%d", round, i), DeviceToken: tok})
				}
			}
			_, err := w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: "b-own-password", DeviceLabel: "x", DeviceToken: tok})
			if !errors.Is(err, command.ErrAccountLocked) {
				t.Fatalf("B's right password after the guesses: %v, want the lock", err)
			}
			if n := lockEventsOf(w.rig.logins.Events, w.mB.ID()); n != 1 {
				t.Fatalf("%d lock events for B, want 1: B's company must be told", n)
			}
		})
	}
}

// (b) Tokens minted before an admin reset keep no budget after it: the reset moves the login's password
// epoch, so the trust lapses with no clean-up.
func TestKnownBrowser_TokensMintedBeforeAResetGiveNothingAfterIt(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	devices := logintest.NewFakeDeviceCounts()
	rig.handler = rig.handler.WithDeviceCounts(devices)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, "old-password-1")
	settleLogin(t, rig, m)
	var toks []command.DeviceToken
	for range 3 {
		res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "old-password-1", DeviceLabel: "x"})
		if err != nil {
			t.Fatal(err)
		}
		toks = append(toks, res.DeviceToken)
	}
	if devices.TrustRows() != 3 {
		t.Fatalf("%d trust rows after three sign-ins, want 3 (the settled own password is trusted)", devices.TrustRows())
	}
	admin := newUUIDPerson(t)
	if err := rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.ResetPasswordByAdmin(hashOf(t, "new-temp-password-9"), admin.ID(), testNow.Add(24*time.Hour), testNow)
	}); err != nil {
		t.Fatal(err)
	}
	devices.ClearLogin(m.ID())
	for i, tok := range toks {
		for j := range person.MaxFailedLogins - 1 {
			_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: fmt.Sprintf("g-%d-%d", i, j), DeviceToken: tok})
		}
	}
	_, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "new-temp-password-9", DeviceLabel: "x", DeviceToken: toks[2]})
	if !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("the new password after 27 guesses: %v, want the lock", err)
	}
}

// A temporary password (an admin's, must-change) is never a proof of trust: its sign-in answers a token and
// trusts nothing, so the browser's wrong passwords count on the login.
func TestKnownBrowser_ATemporaryPasswordSessionTrustsNothing(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	devices := logintest.NewFakeDeviceCounts()
	rig.handler = rig.handler.WithDeviceCounts(devices)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, "x")
	seedTemporaryPasswordSettled(t, rig, m, "temp-password-1")
	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "temp-password-1", DeviceLabel: "x"})
	if err != nil || res.DeviceToken == "" {
		t.Fatalf("temporary sign-in: %v, token %q", err, res.DeviceToken)
	}
	if devices.TrustRows() != 0 {
		t.Fatalf("%d trust rows, want none for a temporary password", devices.TrustRows())
	}
	_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong", DeviceToken: res.DeviceToken})
	if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != 1 {
		t.Fatalf("login count %d, want 1: an untrusted browser counts on the login", n)
	}
	if devices.Rows() != 0 {
		t.Fatalf("%d browser counter rows, want none", devices.Rows())
	}
}

// A password change ends the trust of every browser: the next wrong passwords of a token that was known
// count on the login again, until a sign-in with the new (settled) password trusts the browser once more.
func TestKnownBrowser_APasswordChangeEndsTheTrust(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	devices := logintest.NewFakeDeviceCounts()
	rig.handler = rig.handler.WithDeviceCounts(devices)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, "first-password-1")
	settleLogin(t, rig, m)
	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "first-password-1", DeviceLabel: "x"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong", DeviceToken: res.DeviceToken})
	if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != 0 {
		t.Fatalf("a trusted browser counted on the login (%d)", n)
	}
	if err := rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.ChangePassword(hashOf(t, "second-password-2"), testNow.Add(-time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong", DeviceToken: res.DeviceToken})
	if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != 1 {
		t.Fatalf("login count %d after the change, want 1: the old trust is over", n)
	}
}

// Two companies, trust on one: a browser that signed in as the person with company A's password is known on
// A only. Its wrong passwords count on A's row of the browser when A's password is the one tried alone, and
// on B's login always.
func TestKnownBrowser_TrustIsPerLogin(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	devices := logintest.NewFakeDeviceCounts()
	w.rig.handler = w.rig.handler.WithDeviceCounts(devices)
	w.setPasswordAt(t, w.mA, choicePassword, settled)
	w.setPasswordAt(t, w.mB, "b-own-password", settled)
	res, err := w.login(t, choicePassword)
	if err != nil || res.MembershipID != w.mA.ID() {
		t.Fatalf("A's password: %v in %s", err, res.MembershipID)
	}
	if devices.TrustedAt(w.mA.ID(), deviceDigestOf(t, w.rig, w.person.Email(), res.DeviceToken)).IsZero() {
		t.Fatal("the browser is not trusted on A")
	}
	if !devices.TrustedAt(w.mB.ID(), deviceDigestOf(t, w.rig, w.person.Email(), res.DeviceToken)).IsZero() {
		t.Fatal("the browser is trusted on B, whose password it did not prove")
	}
	for range person.MaxFailedLogins - 1 {
		_, _ = w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: "guess", DeviceToken: res.DeviceToken})
	}
	if n := loginOf(t, w.rig.logins, w.mB.ID()).FailedLoginCount(); n != person.MaxFailedLogins-1 {
		t.Fatalf("B's login count %d, want %d: B is not trusted", n, person.MaxFailedLogins-1)
	}
	if n := loginOf(t, w.rig.logins, w.mA.ID()).FailedLoginCount(); n != 0 {
		t.Fatalf("A's login count %d, want 0: the browser is trusted on A", n)
	}
}

// (c) The one-step known-browser success clears only its own count: a stranger's nine guesses stay.
func TestKnownBrowser_APlainKnownBrowsersSuccessLeavesTheStrangersCount(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	rig.handler = rig.handler.WithDeviceCounts(logintest.NewFakeDeviceCounts())
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, "owner-password-1")
	settleLogin(t, rig, m)
	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "owner-password-1", DeviceLabel: "x"})
	if err != nil {
		t.Fatal(err)
	}
	for range person.MaxFailedLogins - 1 {
		_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "stranger-guess"})
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "owner-password-1", DeviceLabel: "x", DeviceToken: res.DeviceToken}); err != nil {
		t.Fatal(err)
	}
	if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != person.MaxFailedLogins-1 {
		t.Fatalf("count %d, want %d", n, person.MaxFailedLogins-1)
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "stranger-guess"}); !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("the stranger's tenth guess: %v, want the lock", err)
	}
}

// settleLogin makes m's stored password older than the lockout window (the person's own, settled).
func settleLogin(t *testing.T, rig wiredLoginRig, m *membership.Membership) {
	t.Helper()
	l := loginOf(t, rig.logins, m.ID())
	rig.logins.Seed(login.UnmarshalFromDB(login.Snapshot{
		Owner: login.OwnerOf(m), PasswordHash: l.PasswordHash(), SecurityStamp: l.SecurityStamp(), PasswordSetAt: settled,
	}))
}

// seedTemporaryPasswordSettled stores m's login with plain as an admin's temporary password set long ago.
func seedTemporaryPasswordSettled(t *testing.T, rig wiredLoginRig, m *membership.Membership, plain string) {
	t.Helper()
	rig.logins.Seed(login.UnmarshalFromDB(login.Snapshot{
		Owner: login.OwnerOf(m), PasswordHash: hashOf(t, plain), SecurityStamp: person.NewSecurityStamp(),
		MustChangePassword: true, TemporaryPasswordExpiresAt: testNow.Add(24 * time.Hour), PasswordSetAt: settled,
	}))
}

// deviceDigestOf is the digest the counters key the browser of token by.
func deviceDigestOf(t *testing.T, rig wiredLoginRig, addr email.Address, token command.DeviceToken) login.DeviceDigest {
	t.Helper()
	id, ok := rig.issuer.VerifyDeviceToken(addr, token.Reveal())
	if !ok {
		t.Fatal("the token does not verify")
	}
	return rig.issuer.DeviceDigest(id)
}

// A password the person set inside the lockout window is not yet trusted (ruling 1, login.PasswordSettled):
// the sign-in answers a token and trusts nothing, so the browser's wrong passwords count on the login (F7 re-review N2;
// removing the gate in trustBrowser fails this test).
func TestKnownBrowser_APasswordSetInsideTheWindowTrustsNothingYet(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	devices := logintest.NewFakeDeviceCounts()
	rig.handler = rig.handler.WithDeviceCounts(devices)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, "first-password-1")
	settleLogin(t, rig, m)
	if err := rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.ChangePassword(hashOf(t, "second-password-2"), testNow.Add(-person.LockoutWindow+time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "second-password-2", DeviceLabel: "x"})
	if err != nil || res.DeviceToken == "" {
		t.Fatalf("sign-in with the new password: %v, token %q", err, res.DeviceToken)
	}
	if devices.TrustRows() != 0 {
		t.Fatalf("%d trust rows, want none for a password set inside the window", devices.TrustRows())
	}
	_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong", DeviceToken: res.DeviceToken})
	if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != 1 {
		t.Fatalf("login count %d, want 1: the browser is not trusted yet", n)
	}
}
