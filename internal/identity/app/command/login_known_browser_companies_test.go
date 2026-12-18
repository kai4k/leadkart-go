package command_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// A person in two companies, with and without the browser trusted on each (ADR 0079 amendment, the known
// browser; review F7 C1). A token is known on a login only where a sign-in proved that login's password, so
// the same token routes one login of an attempt to the browser's rows and another to the login's.

const secondPassword = "second company's own password"

// twoCompaniesKnown is a person in two companies whose logins hold passwords older than the lockout window,
// with the known browsers' counters wired: A's is choicePassword, B's is bPassword (the same when equal).
func twoCompaniesKnown(t *testing.T, bPassword string) (twoCompanies, *logintest.FakeDeviceCounts) {
	t.Helper()
	w := newTwoCompanies(t)
	devices := logintest.NewFakeDeviceCounts()
	w.rig.handler = w.rig.handler.WithDeviceCounts(devices)
	w.setPasswordAt(t, w.mA, choicePassword, settled)
	w.setPasswordAt(t, w.mB, bPassword, settled)
	return w, devices
}

// browserTrustedOn signs the person in as a new browser and answers its token: with different passwords the
// sign-in is A's session (trusted on A only); with the same one it is the choice, taken at A (trusted on both).
func (w twoCompanies) browserTrustedOn(t *testing.T, both bool) command.DeviceToken {
	t.Helper()
	if !both {
		res, err := w.login(t, choicePassword)
		if err != nil || res.DeviceToken == "" {
			t.Fatalf("A's sign-in: %v, token %q", err, res.DeviceToken)
		}
		return res.DeviceToken
	}
	choice := w.choice(t)
	res, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: w.mA.ID(), DeviceLabel: "laptop"})
	if err != nil || res.DeviceToken == "" {
		t.Fatalf("the choice: %v, token %q", err, res.DeviceToken)
	}
	return res.DeviceToken
}

// Where an attempt's counts land follows the trust, login by login: a token never trusted anywhere counts
// on both logins, one trusted on A only on A's browser rows and B's login, one trusted on both on the browser's
// rows only, and the answers (the lock's schedule) are the unknown address's in every case.
func TestKnownBrowser_TwoCompaniesCountWhereTheBrowserIsTrusted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		same  bool // the logins share a password
		token func(t *testing.T, w twoCompanies) command.DeviceToken
		// where the wrong passwords count: on each login's own row, on each of the browser's
		loginA, loginB, deviceA, deviceB bool
		wantTrustA, wantTrustB           bool
	}{
		{"no trust anywhere: a valid token that signed in nowhere", false,
			func(t *testing.T, w twoCompanies) command.DeviceToken {
				return command.DeviceToken(w.rig.issuer.IssueDeviceToken(w.person.Email(), mustDeviceID(t)))
			}, true, true, false, false, false, false},
		{"trusted on A only", false,
			func(t *testing.T, w twoCompanies) command.DeviceToken { return w.browserTrustedOn(t, false) },
			false, true, true, false, true, false},
		{"trusted on both", true,
			func(t *testing.T, w twoCompanies) command.DeviceToken { return w.browserTrustedOn(t, true) },
			false, false, true, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bPassword := secondPassword
			if tc.same {
				bPassword = choicePassword
			}
			w, devices := twoCompaniesKnown(t, bPassword)
			token := tc.token(t, w)
			digest := deviceDigestOf(t, w.rig, w.person.Email(), token)
			if got := !devices.TrustedAt(w.mA.ID(), digest).IsZero(); got != tc.wantTrustA {
				t.Fatalf("trusted on A = %v, want %v", got, tc.wantTrustA)
			}
			if got := !devices.TrustedAt(w.mB.ID(), digest).IsZero(); got != tc.wantTrustB {
				t.Fatalf("trusted on B = %v, want %v", got, tc.wantTrustB)
			}
			var got []outcome
			for range person.MaxFailedLogins + 1 {
				_, err := w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: "WRONG-password", DeviceToken: token})
				got = append(got, classify(t, err))
			}
			if want := lockoutSurface(); !equalOutcomes(got, want) {
				t.Fatalf("answers %v, want the unknown address's schedule %v", got, want)
			}
			// Every attempt counted where the browser is trusted or not, never in both places.
			holds := func(counted, want bool, what string) {
				t.Helper()
				if counted != want {
					t.Errorf("%s: counted=%v, want %v", what, counted, want)
				}
			}
			holds(loginOf(t, w.rig.logins, w.mA.ID()).FailedLoginCount() >= person.MaxFailedLogins, tc.loginA, "A's login")
			holds(loginOf(t, w.rig.logins, w.mB.ID()).FailedLoginCount() >= person.MaxFailedLogins, tc.loginB, "B's login")
			holds(devices.State(w.mA.ID(), digest).FailedCount >= person.MaxFailedLogins, tc.deviceA, "the browser on A")
			holds(devices.State(w.mB.ID(), digest).FailedCount >= person.MaxFailedLogins, tc.deviceB, "the browser on B")
			holds(loginOf(t, w.rig.logins, w.mA.ID()).FailedLoginCount()+loginOf(t, w.rig.logins, w.mB.ID()).FailedLoginCount()+devices.State(w.mA.ID(), digest).FailedCount+devices.State(w.mB.ID(), digest).FailedCount > 0, true, "any row")
		})
	}
}

// Whatever token an attempt carries, its work is the same: one verify per login (two here), and the counter
// statements of a token that is no known browser (none, another email's, tampered, malformed, expired, or a
// valid one trusted nowhere) are exactly an unknown browser's, with no read of any trust. A valid token pays
// one read of its trust and at most one statement per side. With and without trust on each login.
func TestLogin_TwoCompaniesEveryKindOfDeviceTokenCostsTheSameVerifies(t *testing.T) {
	t.Parallel()
	for _, right := range []bool{false, true} {
		for _, shape := range []string{"trusted on A only", "trusted on both", "trusted nowhere"} {
			t.Run(shape, func(t *testing.T) {
				t.Parallel()
				bPassword := secondPassword
				if shape == "trusted on both" {
					bPassword = choicePassword
				}
				w, devices := twoCompaniesKnown(t, bPassword)
				var valid command.DeviceToken
				switch shape {
				case "trusted nowhere":
					valid = command.DeviceToken(w.rig.issuer.IssueDeviceToken(w.person.Email(), mustDeviceID(t)))
				default:
					valid = w.browserTrustedOn(t, shape == "trusted on both")
				}
				parts := strings.Split(valid.Reveal(), ".")
				tampered := command.DeviceToken(strings.Join([]string{parts[0], parts[1], parts[2], "AAAA" + parts[3][4:]}, "."))
				expired := command.DeviceToken(w.rig.issuer.IssueDeviceToken(w.person.Email(), mustDeviceID(t)))
				*w.rig.clock = w.rig.clock.Add(jwt.DeviceTokenTTL + time.Hour)
				bad := map[string]command.DeviceToken{
					"none": "", "another email's": command.DeviceToken(w.rig.issuer.IssueDeviceToken(otherAddress(t), mustDeviceID(t))),
					"tampered": tampered, "malformed": "v1.x.y.z", "expired": expired,
				}
				password := "WRONG-password"
				if right {
					password = choicePassword
				}
				type work struct{ verifies, statements, trustReads, deviceStatements int }
				run := func(token command.DeviceToken) work {
					spy := &verifySpy{}
					h := w.rig.handler.WithPasswordVerifier(spy.verify)
					statements, trusts, devs := w.rig.logins.CounterCalls(), devices.TrustCalls(), devices.Calls()
					_, err := h.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: password, DeviceLabel: "laptop", DeviceToken: token})
					if err != nil && !errors.Is(err, command.ErrInvalidCredentials) && !errors.Is(err, command.ErrAccountLocked) {
						var choice *command.CompanyChoiceRequiredError
						if !errors.As(err, &choice) {
							t.Fatalf("unexpected error %v", err)
						}
					}
					return work{len(spy.snapshot()), w.rig.logins.CounterCalls() - statements + devices.Calls() - devs, devices.TrustCalls() - trusts, devices.Calls() - devs}
				}
				none := run("")
				if none.verifies != 2 {
					t.Errorf("right=%v: no token costs %d verifies, want 2 (one per login)", right, none.verifies)
				}
				// A right password opens a session, which trusts the browser it signs in: only the verifies are
				// compared then. A wrong one is the attempt itself: a token that is no known browser costs exactly
				// what none costs and reads no trust.
				for name, token := range bad {
					got := run(token)
					if got.verifies != none.verifies {
						t.Errorf("right=%v %s runs %d verifies, want %d", right, name, got.verifies, none.verifies)
					}
					if !right && got != none {
						t.Errorf("%s costs %+v, want what no token costs, %+v", name, got, none)
					}
				}
				// A new valid token each time: the previous attempt may have locked this one.
				got := run(w.freshToken(t, shape))
				if got.verifies != none.verifies {
					t.Errorf("right=%v: a valid token runs %d verifies, want %d", right, got.verifies, none.verifies)
				}
				// The one branch that differs, the ruling's: a valid token reads its trust once and may count on a
				// second side (the logins' rows and the browser's), at most one more statement.
				if !right && (got.trustReads != 1 || got.statements > none.statements+1) {
					t.Errorf("a valid token costs %+v, want one trust read and at most one statement more than %+v", got, none)
				}
			})
		}
	}
}

// freshToken is a valid, unexpired token of the shape (the clock was moved on past the first one's life).
func (w twoCompanies) freshToken(t *testing.T, shape string) command.DeviceToken {
	t.Helper()
	switch shape {
	case "trusted nowhere":
		return command.DeviceToken(w.rig.issuer.IssueDeviceToken(w.person.Email(), mustDeviceID(t)))
	default:
		return w.browserTrustedOn(t, shape == "trusted on both")
	}
}

// A trust last renewed more than the token's life ago counts for nothing, purge or no purge (F7 re-review N6):
// any login's sign-in renews the token, so the token outlives an idle login's trust. The wrong passwords of
// such a browser count on that login, as an unknown browser's do; a trust renewed inside the life counts on
// the browser's rows.
func TestKnownBrowser_ATrustNotRenewedWithinTheTokensLifeCountsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		renewedAgo time.Duration
		onDevice   bool
	}{
		{"renewed inside the life", login.DeviceTrustTTL - time.Hour, true},
		{"last renewed past the life", login.DeviceTrustTTL + time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, devices := twoCompaniesKnown(t, secondPassword)
			token := command.DeviceToken(w.rig.issuer.IssueDeviceToken(w.person.Email(), mustDeviceID(t)))
			digest := deviceDigestOf(t, w.rig, w.person.Email(), token)
			epoch := loginOf(t, w.rig.logins, w.mB.ID()).PasswordSetAt()
			if err := devices.Trust(t.Context(), digest, []login.TrustGrant{{Login: w.mB.ID(), PasswordSetAt: epoch}}, testNow.Add(-tc.renewedAgo)); err != nil {
				t.Fatal(err)
			}
			if _, err := w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: "WRONG-password", DeviceToken: token}); err == nil {
				t.Fatal("a wrong password signed in")
			}
			onLogin := loginOf(t, w.rig.logins, w.mB.ID()).FailedLoginCount()
			onBrowser := devices.State(w.mB.ID(), digest).FailedCount
			if tc.onDevice && (onBrowser != 1 || onLogin != 0) {
				t.Fatalf("browser rows %d, login %d: want the attempt on the browser's rows only", onBrowser, onLogin)
			}
			if !tc.onDevice && (onBrowser != 0 || onLogin != 1) {
				t.Fatalf("browser rows %d, login %d: want the attempt on the login only", onBrowser, onLogin)
			}
		})
	}
}
