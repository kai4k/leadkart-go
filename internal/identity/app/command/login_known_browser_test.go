package command_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// The known browser (ADR 0079 amendment, review finding F7; OWASP device cookie): a browser that signed in
// as an email before sends the device token it was given, counts its wrong passwords on its own rows and
// neither reads nor writes the login's own count or lock. These tests are the command layer over fakes; the
// statements and their parity with the rule are pinned at the adapter (device_counts_pg_integration_test.go).

const knownPassword = "correct horse battery staple"

// knownRig is the rig of a person who holds a confirmed second factor (so the sign-in is two steps and a
// step-up is possible), with the known browsers' counters wired.
type knownRig struct {
	mfaRig
	devices *logintest.FakeDeviceCounts
	p       *person.Person
	m       *membership.Membership
	secret  string
}

func newKnownRig(t *testing.T) knownRig {
	t.Helper()
	return knownRigOver(t, newMfaRig(t, false))
}

// knownRigOver is the rig of a person with a second factor over the MFA rig given.
func knownRigOver(t *testing.T, rig mfaRig) knownRig {
	t.Helper()
	devices := logintest.NewFakeDeviceCounts()
	rig.handler = rig.handler.WithDeviceCounts(devices)
	p := newUUIDPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig.wiredLoginRig, p, m, knownPassword)
	settleLogin(t, rig.wiredLoginRig, m)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	return knownRig{mfaRig: rig, devices: devices, p: p, m: m, secret: seedConfirmedFactor(t, rig.factors, p.ID().String())}
}

// advance moves the rig's clock on by d.
func (r knownRig) advance(d time.Duration) { *r.clock = r.clock.Add(d) }

// signIn is the owner's full sign-in with token (empty: an unknown browser), through the second step: the
// session it opens and the device token it answers.
func (r knownRig) signIn(t *testing.T, token command.DeviceToken) (command.LoginResult, error) {
	t.Helper()
	_, err := r.handler.Handle(t.Context(), command.LoginCommand{Email: r.p.Email(), Password: knownPassword, DeviceLabel: "unit", DeviceToken: token})
	var required *command.MfaRequiredError
	if !errors.As(err, &required) {
		return command.LoginResult{}, err
	}
	// Each TOTP step is accepted once: every sign-in gives its code in a step of its own.
	r.advance(time.Minute)
	return r.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{
		Token: required.Challenge.Token, Code: codeAt(t, r.secret, *r.clock), DeviceToken: token,
	})
}

// wrong is one wrong password of a browser with token.
func (r knownRig) wrong(t *testing.T, token command.DeviceToken) error {
	t.Helper()
	_, err := r.handler.Handle(t.Context(), command.LoginCommand{Email: r.p.Email(), Password: "WRONG-password", DeviceToken: token})
	if err == nil {
		t.Fatal("a wrong password signed in")
	}
	return err
}

// firstDeviceToken is the token of a browser that has signed in once.
func (r knownRig) firstDeviceToken(t *testing.T) command.DeviceToken {
	t.Helper()
	res, err := r.signIn(t, "")
	if err != nil {
		t.Fatalf("the first sign-in: %v", err)
	}
	if res.DeviceToken == "" {
		t.Fatal("a full sign-in answered no device token")
	}
	return res.DeviceToken
}

func (r knownRig) loginRow(t *testing.T) *login.Login {
	t.Helper()
	return loginOf(t, r.logins, r.m.ID())
}

// The F7 attack: anyone who knows an address keeps its login locked for a day. The owner's known browser
// signs in every time, through both steps.
func TestKnownBrowser_TheF7AttackForADayLeavesTheOwnersBrowserSigningIn(t *testing.T) {
	t.Parallel()
	r := newKnownRig(t)
	token := r.firstDeviceToken(t)

	strangerLocksTheLogin := func() {
		for range person.MaxFailedLogins {
			r.fail(t, "")
		}
	}
	for round := range 4 { // a simulated day and then some: 4 x (8h + 1m + 4h)
		r.advance(8 * time.Hour)
		strangerLocksTheLogin()
		if !r.loginRow(t).IsLocked(*r.clock) {
			t.Fatalf("round %d: the stranger did not lock the login (the unknown browsers' rule is today's)", round)
		}
		// Minutes later, and again hours later, the owner's browser signs in through both steps.
		for _, later := range []time.Duration{time.Minute, 4 * time.Hour} {
			r.advance(later)
			strangerLocksTheLogin()
			res, err := r.signIn(t, token)
			if err != nil {
				t.Fatalf("round %d +%v: the owner's known browser: %v", round, later, err)
			}
			if res.AccessToken == "" || res.DeviceToken == "" {
				t.Fatalf("round %d +%v: no session or no renewed device token", round, later)
			}
			token = res.DeviceToken
		}
	}
}

// A signed-in person's step-up is counted where their browser is counted: the known browser steps up under
// the stranger's lock, an unknown one meets it (today's rule).
func TestKnownBrowser_StepUpWorksUnderAStrangersLock(t *testing.T) {
	t.Parallel()
	r := newKnownRig(t)
	token := r.firstDeviceToken(t)
	res, err := r.signIn(t, token)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := r.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	for range person.MaxFailedLogins {
		r.fail(t, "")
	}
	session := command.SignedInSession{
		PersonID: r.p.ID(), LoginID: membership.ID(claims.MembershipID), FamilyID: refreshtoken.FamilyID(claims.FamilyID),
	}
	stepUp := func(s command.SignedInSession) error {
		r.advance(time.Minute)
		_, err := r.handler.NewStepUp().Handle(t.Context(), command.StepUpCommand{Session: s, Claims: *claims, Code: codeAt(t, r.secret, *r.clock)})
		return err
	}

	if err := stepUp(session); !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("an unknown browser's step-up under the lock: %v, want the lock (today's rule)", err)
	}
	known := session
	known.Device = token
	if err := stepUp(known); err != nil {
		t.Fatalf("the known browser's step-up under the lock: %v", err)
	}
	// A device token of someone else's address is an unknown browser: it meets the lock too.
	foreign := session
	foreign.Device = command.DeviceToken(r.issuer.IssueDeviceToken(otherAddress(t), mustDeviceID(t)))
	if err := stepUp(foreign); !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("a foreign token's step-up: %v, want the lock", err)
	}
}

// A stranger gets no more guesses than today, and the owner's sign-in does not hand them fresh ones: the
// owner's success clears the browser's count, never the login's.
func TestKnownBrowser_AStrangerGetsNoMoreGuessesAlsoAfterTheOwnerSignsIn(t *testing.T) {
	t.Parallel()
	r := newKnownRig(t)
	token := r.firstDeviceToken(t)

	for range person.MaxFailedLogins - 1 {
		r.fail(t, "")
	}
	if n := r.loginRow(t).FailedLoginCount(); n != person.MaxFailedLogins-1 {
		t.Fatalf("the stranger's count %d, want %d", n, person.MaxFailedLogins-1)
	}
	if _, err := r.signIn(t, token); err != nil {
		t.Fatalf("the owner's known browser: %v", err)
	}
	if n := r.loginRow(t).FailedLoginCount(); n != person.MaxFailedLogins-1 {
		t.Fatalf("the stranger's count after the owner's sign-in is %d, want it untouched at %d", n, person.MaxFailedLogins-1)
	}
	if err := r.wrong(t, ""); !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("the stranger's tenth guess: %v, want the lock (no fresh guesses after the owner signed in)", err)
	}
}

// An unknown browser's right password still clears the login's own count, as it always did.
func TestKnownBrowser_AnUnknownBrowsersSuccessStillClearsTheLoginsCount(t *testing.T) {
	t.Parallel()
	r := newKnownRig(t)
	for range 3 {
		r.fail(t, "")
	}
	if _, err := r.signIn(t, ""); err != nil {
		t.Fatal(err)
	}
	if n := r.loginRow(t).FailedLoginCount(); n != 0 {
		t.Fatalf("count %d after an unknown browser's right password, want 0", n)
	}
}

// Ten wrong passwords from the known browser lock that browser and not others.
func TestKnownBrowser_TenWrongLockThatBrowserAndNotOthers(t *testing.T) {
	t.Parallel()
	r := newKnownRig(t)
	token := r.firstDeviceToken(t)
	other := r.firstDeviceToken(t) // a second browser of the owner

	var err error
	for i := range person.MaxFailedLogins {
		err = r.wrong(t, token)
		if i < person.MaxFailedLogins-1 {
			if left, ok := command.AttemptsLeftFromError(err); !ok || left != person.MaxFailedLogins-1-i {
				t.Fatalf("wrong password %d from the known browser: %v (left %d), want %d tries left", i+1, err, left, person.MaxFailedLogins-1-i)
			}
		}
	}
	if !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("the tenth wrong password: %v, want the lock", err)
	}
	if _, err := r.signIn(t, token); !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("the locked browser with the right password: %v, want the lock", err)
	}
	if _, err := r.signIn(t, other); err != nil {
		t.Fatalf("another known browser: %v", err)
	}
	if _, err := r.signIn(t, ""); err != nil {
		t.Fatalf("an unknown browser: %v", err)
	}
	if row := r.loginRow(t); row.FailedLoginCount() != 0 || row.IsLocked(*r.clock) {
		t.Fatalf("the login's own count was touched by the known browser: count %d, locked %v", row.FailedLoginCount(), row.IsLocked(*r.clock))
	}
}

// A known browser's wrong passwords never reach the login's own count, and its lock is not announced as the
// address's.
func TestKnownBrowser_NeverWritesTheLoginsOwnCountOrAnnouncesItsLock(t *testing.T) {
	t.Parallel()
	r := newKnownRig(t)
	token := r.firstDeviceToken(t)
	for range person.MaxFailedLogins {
		r.fail(t, token)
	}
	row := r.loginRow(t)
	if row.FailedLoginCount() != 0 || !row.LastFailedLoginAt().IsZero() || row.IsLocked(*r.clock) {
		t.Fatalf("the login row changed: count %d, locked %v", row.FailedLoginCount(), row.IsLocked(*r.clock))
	}
	for _, ev := range r.logins.Events {
		if _, ok := ev.(login.AccountLockedEvent); ok {
			t.Fatal("a known browser's lock was announced as the login's")
		}
	}
	if r.devices.Rows() != 1 {
		t.Fatalf("%d browser rows, want 1", r.devices.Rows())
	}
}

// A token of another email, a tampered one, an expired one and a malformed one are each an unknown browser:
// they count on the login's own row, touch no browser row, and answer as no token at all. Each case runs on
// a rig of its own against the token of THAT rig's person (review M-T: the tampered case is the person's
// own token with one byte changed, so the MAC check alone refuses it).
func TestKnownBrowser_AnythingButAValidTokenIsAnUnknownBrowser(t *testing.T) {
	t.Parallel()
	oneByteOff := func(valid command.DeviceToken, part int) command.DeviceToken {
		parts := strings.Split(valid.Reveal(), ".")
		flipped := "A"
		if strings.HasPrefix(parts[part], "A") {
			flipped = "B"
		}
		parts[part] = flipped + parts[part][1:]
		return command.DeviceToken(strings.Join(parts, "."))
	}
	cases := map[string]func(r knownRig, valid command.DeviceToken) command.DeviceToken{
		"none": func(knownRig, command.DeviceToken) command.DeviceToken { return "" },
		"another email's": func(r knownRig, _ command.DeviceToken) command.DeviceToken {
			return command.DeviceToken(r.issuer.IssueDeviceToken(otherAddress(t), mustDeviceID(t)))
		},
		"the same email, one byte of the MAC changed": func(_ knownRig, valid command.DeviceToken) command.DeviceToken { return oneByteOff(valid, 3) },
		"the same email, one byte of the id changed":  func(_ knownRig, valid command.DeviceToken) command.DeviceToken { return oneByteOff(valid, 1) },
		"malformed": func(knownRig, command.DeviceToken) command.DeviceToken { return "v1.not.a.token" },
		"oversized": func(knownRig, command.DeviceToken) command.DeviceToken {
			return command.DeviceToken(strings.Repeat("x", 4096))
		},
	}
	want := []outcome{outcomeInvalid, outcomeInvalid, outcomeInvalid}
	for name, forge := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newKnownRig(t)
			token := forge(r, r.firstDeviceToken(t))
			callsBefore := r.devices.Calls()
			var got []outcome
			for range 3 {
				got = append(got, classify(t, r.wrong(t, token)))
			}
			if !equalOutcomes(got, want) {
				t.Errorf("%v, want %v", got, want)
			}
			if n := r.loginRow(t).FailedLoginCount(); n != 3 {
				t.Errorf("the login's count is %d, want 3 (an unknown browser counts on the login)", n)
			}
			if r.devices.Calls() != callsBefore {
				t.Error("a browser's row was touched by an unknown browser")
			}
		})
	}
	// Expired: valid when issued, 180 days and a second later it is not.
	t.Run("expired", func(t *testing.T) {
		t.Parallel()
		r := newKnownRig(t)
		valid := r.firstDeviceToken(t)
		before := r.devices.Calls()
		r.advance(jwt.DeviceTokenTTL + time.Second)
		if err := r.wrong(t, valid); err == nil || r.devices.Calls() != before {
			t.Errorf("an expired token reached a browser row (calls %d, was %d)", r.devices.Calls(), before)
		}
		if n := r.loginRow(t).FailedLoginCount(); n != 1 {
			t.Errorf("the login's count is %d, want 1", n)
		}
	})
}

// Only a full sign-in answers a token, and the same browser is renewed (same id); a browser that sent none is
// a new one.
func TestKnownBrowser_OnlyAFullSignInAnswersATokenAndRenewsTheSameBrowser(t *testing.T) {
	t.Parallel()
	r := newKnownRig(t)
	token := r.firstDeviceToken(t)
	id, ok := r.issuer.VerifyDeviceToken(r.p.Email(), token.Reveal())
	if !ok {
		t.Fatal("the first token does not verify")
	}
	r.advance(24 * time.Hour)
	res, err := r.signIn(t, token)
	if err != nil {
		t.Fatal(err)
	}
	renewed, ok := r.issuer.VerifyDeviceToken(r.p.Email(), res.DeviceToken.Reveal())
	if !ok || renewed != id {
		t.Fatalf("the renewed token: verifies %v, same device id %v", ok, renewed == id)
	}
	if res.DeviceToken == token {
		t.Error("the token was not renewed (same issue time)")
	}
	other, err := r.signIn(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := r.issuer.VerifyDeviceToken(r.p.Email(), other.DeviceToken.Reveal()); got == id {
		t.Error("a browser that sent no token was given the device id of another")
	}
}

// The company choice completes a full sign-in and answers a device token; a company switch is no sign-in and
// answers none.
func TestKnownBrowser_ACompanyChoiceAnswersATokenAndASwitchNone(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.rig.handler = w.rig.handler.WithDeviceCounts(logintest.NewFakeDeviceCounts())
	_, err := w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: choicePassword, DeviceLabel: "unit"})
	var choice *command.CompanyChoiceRequiredError
	if !errors.As(err, &choice) {
		t.Fatalf("Handle: %v, want a company choice", err)
	}
	res, err := w.rig.handler.NewChooseCompany(unlimitedAttempts{}).Handle(t.Context(), command.ChooseCompanyCommand{
		Token: choice.Choice.Token, MembershipID: w.mB.ID(), DeviceLabel: "unit",
	})
	if err != nil {
		t.Fatalf("choose: %v", err)
	}
	if res.DeviceToken == "" {
		t.Fatal("the company choice completes a full sign-in and answers a device token")
	}
	claims, err := w.rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	sw, err := w.rig.handler.NewSwitchCompany(unlimitedAttempts{}).Handle(t.Context(), command.SwitchCompanyCommand{
		PersonID: w.person.ID(), Stamp: claims.SecurityStamp, CurrentFamily: refreshtoken.FamilyID(claims.FamilyID),
		CurrentMembership: w.mB.ID(), MembershipID: w.mA.ID(),
	})
	if err != nil {
		t.Fatalf("switch: %v", err)
	}
	if sw.DeviceToken != "" {
		t.Fatal("a company switch answered a device token")
	}
}

// The token never prints: every printer of a command or result holding one redacts it.
func TestKnownBrowser_TheTokenIsRedactedInEveryPrinter(t *testing.T) {
	t.Parallel()
	const secret = "v1.AAAAAAAAAAAAAAAAAAAAAA.1766048400.SECRETMACSECRETMACSECRETMACSECRETMACSECRETMAC"
	tok := command.DeviceToken(secret)
	for name, v := range map[string]any{
		"DeviceToken":                tok,
		"LoginCommand":               command.LoginCommand{Password: "x", DeviceToken: tok},
		"LoginResult":                command.LoginResult{DeviceToken: tok},
		"ChooseCompanyCommand":       command.ChooseCompanyCommand{DeviceToken: tok},
		"SignedInSession":            command.SignedInSession{Device: tok},
		"StepUpCommand":              command.StepUpCommand{Session: command.SignedInSession{Device: tok}},
		"MfaLoginCommand":            command.MfaLoginCommand{DeviceToken: tok},
		"MfaEnrolmentConfirmCommand": command.MfaEnrolmentConfirmCommand{DeviceToken: tok},
	} {
		for verb, out := range map[string]string{
			"%v": fmt.Sprintf("%v", v), "%+v": fmt.Sprintf("%+v", v), "%#v": fmt.Sprintf("%#v", v), "%s": fmt.Sprintf("%s", v),
			"json": jsonOf(t, v),
		} {
			if strings.Contains(out, "SECRETMAC") || strings.Contains(out, secret) {
				t.Errorf("%s %s printed the token: %s", name, verb, out)
			}
		}
	}
}

func otherAddress(t *testing.T) email.Address {
	t.Helper()
	a, err := email.New("someone-else@example.test")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func mustDeviceID(t *testing.T) jwt.DeviceID {
	t.Helper()
	id, err := jwt.NewDeviceID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The device token appears in no log line: the lines a known browser's sign-in and second-factor lock write
// (a notice the outbox refused is logged with the request id and the error) hold neither the token nor the
// digest the counters key it by.
func TestKnownBrowser_TheTokenAppearsInNoLogLine(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	events := &sentEvents{}
	r := knownRigOver(t, newMfaRigWith(t, false, &mfaBudget{allow: 100}, failingLockNotices{events}, events, command.MfaSettings{
		Log:       slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		RequestID: func(context.Context) string { return "req-known" },
	}, nil))
	token := r.firstDeviceToken(t)
	res, err := r.signIn(t, token)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := r.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	known := command.SignedInSession{
		PersonID: r.p.ID(), LoginID: membership.ID(claims.MembershipID), FamilyID: refreshtoken.FamilyID(claims.FamilyID), Device: res.DeviceToken,
	}
	var last error
	for range person.MaxFailedLogins { // ten wrong codes: the lock, and its notice the outbox refuses
		_, last = r.handler.NewStepUp().Handle(t.Context(), command.StepUpCommand{Session: known, Claims: *claims, Code: "000000"})
	}
	if !errors.Is(last, command.ErrAccountLocked) {
		t.Fatalf("the tenth wrong code: %v, want the lock", last)
	}
	out := logs.String()
	if !strings.Contains(out, "req-known") || !strings.Contains(out, "outbox down") {
		t.Fatalf("the log %q does not hold the line this test exists to check", out)
	}
	id, _ := r.issuer.VerifyDeviceToken(r.p.Email(), res.DeviceToken.Reveal())
	digest := r.issuer.DeviceDigest(id)
	for name, secret := range map[string]string{
		"the token": res.DeviceToken.Reveal(), "the signature": strings.Split(res.DeviceToken.Reveal(), ".")[3],
		"the device id": base64.RawURLEncoding.EncodeToString(id[:]), "the digest": base64.RawURLEncoding.EncodeToString(digest[:]),
		"the first token": token.Reveal(),
	} {
		if strings.Contains(out, secret) {
			t.Errorf("a log line holds %s", name)
		}
	}
}

// fail is one wrong-password attempt whose refusal the caller does not look at (only the counts it leaves).
func (r knownRig) fail(t *testing.T, token command.DeviceToken) {
	t.Helper()
	if err := r.wrong(t, token); err == nil {
		t.Fatal("a wrong password was not refused")
	}
}

// The second step counts where the password did: a known browser's wrong codes land on its own row and
// never on the login's, and an unknown browser's land on the login's and never on a browser row.
func TestKnownBrowser_TheSecondStepCountsWhereThePasswordDid(t *testing.T) {
	t.Parallel()
	for _, known := range []bool{true, false} {
		r := newKnownRig(t)
		var token command.DeviceToken
		if known {
			token = r.firstDeviceToken(t)
		}
		_, err := r.handler.Handle(t.Context(), command.LoginCommand{Email: r.p.Email(), Password: knownPassword, DeviceLabel: "unit", DeviceToken: token})
		var required *command.MfaRequiredError
		if !errors.As(err, &required) {
			t.Fatalf("known=%v: the password step answered %v, want the second step", known, err)
		}
		loginBefore := r.loginRow(t).FailedLoginCount()
		rowsBefore := r.devices.State(r.m.ID(), digestForTest(t, r, token)).FailedCount
		for range 3 {
			r.advance(time.Second)
			if _, err := r.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: required.Challenge.Token, Code: "000000", DeviceToken: token}); err == nil {
				t.Fatalf("known=%v: a wrong code signed in", known)
			}
		}
		loginAfter := r.loginRow(t).FailedLoginCount()
		if known && loginAfter != loginBefore {
			t.Fatalf("a known browser's wrong codes moved the login's count %d -> %d", loginBefore, loginAfter)
		}
		if !known && (loginAfter <= loginBefore || r.devices.Rows() != 0) {
			t.Fatalf("an unknown browser's wrong codes: login count %d -> %d, %d browser rows", loginBefore, loginAfter, r.devices.Rows())
		}
		if known && r.devices.State(r.m.ID(), digestForTest(t, r, token)).FailedCount <= rowsBefore {
			t.Fatal("a known browser's wrong codes did not count on its own row")
		}
	}
}

// digestForTest is the digest of the browser token holds (the zero digest for none).
func digestForTest(t *testing.T, r knownRig, token command.DeviceToken) login.DeviceDigest {
	t.Helper()
	if token == "" {
		return login.DeviceDigest{}
	}
	id, ok := r.issuer.VerifyDeviceToken(r.p.Email(), token.Reveal())
	if !ok {
		t.Fatal("the token does not verify")
	}
	return r.issuer.DeviceDigest(id)
}

// A challenge bound to a known browser is answered only by that browser (review M1): the second step presents
// the browser's token again, and the challenge carries only a MAC of its digest. No token, another browser's
// or another person's token refuses it, counting no code anywhere and opening no session; the right token
// signs in.
func TestKnownBrowser_ASecondStepOfABoundChallengeNeedsTheSameBrowser(t *testing.T) {
	t.Parallel()
	r := newKnownRig(t)
	token := r.firstDeviceToken(t)
	_, err := r.handler.Handle(t.Context(), command.LoginCommand{Email: r.p.Email(), Password: knownPassword, DeviceLabel: "unit", DeviceToken: token})
	var required *command.MfaRequiredError
	if !errors.As(err, &required) {
		t.Fatalf("the password step answered %v, want the second step", err)
	}
	r.advance(time.Minute)
	code := codeAt(t, r.secret, *r.clock)
	other := command.DeviceToken(r.issuer.IssueDeviceToken(r.p.Email(), mustDeviceID(t)))
	foreign := command.DeviceToken(r.issuer.IssueDeviceToken(otherAddress(t), mustDeviceID(t)))
	for name, presented := range map[string]command.DeviceToken{"no token": "", "another browser's token": other, "another email's token": foreign} {
		calls := r.devices.Calls()
		rowsBefore, loginBefore := r.devices.State(r.m.ID(), digestForTest(t, r, token)).FailedCount, r.loginRow(t).FailedLoginCount()
		_, err := r.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: required.Challenge.Token, Code: code, DeviceToken: presented})
		if !errors.Is(err, command.ErrMfaChallengeExpired) {
			t.Fatalf("%s: %v, want ErrMfaChallengeExpired", name, err)
		}
		if r.devices.Calls() != calls || r.devices.State(r.m.ID(), digestForTest(t, r, token)).FailedCount != rowsBefore || r.loginRow(t).FailedLoginCount() != loginBefore {
			t.Fatalf("%s: a count moved on a refused second step", name)
		}
	}
	res, err := r.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: required.Challenge.Token, Code: code, DeviceToken: token})
	if err != nil || res.DeviceToken == "" {
		t.Fatalf("the browser's own second step: %v, token %q", err, res.DeviceToken)
	}
}

// A second step with the wrong browser is refused before the challenge spends a code attempt (F7 re-review N4):
// its five attempts are the owner's, not the answer to a request that could never succeed, so the owner's
// own second step, with the right token, still opens the session on the first try.
func TestKnownBrowser_AWrongBrowserSecondStepSpendsNoAttemptOfTheChallenge(t *testing.T) {
	t.Parallel()
	r := newKnownRig(t)
	token := r.firstDeviceToken(t)
	_, err := r.handler.Handle(t.Context(), command.LoginCommand{Email: r.p.Email(), Password: knownPassword, DeviceLabel: "unit", DeviceToken: token})
	var required *command.MfaRequiredError
	if !errors.As(err, &required) {
		t.Fatalf("the password step answered %v, want the second step", err)
	}
	r.advance(time.Minute)
	code := codeAt(t, r.secret, *r.clock)
	other := command.DeviceToken(r.issuer.IssueDeviceToken(r.p.Email(), mustDeviceID(t)))
	before := r.strikes.total()
	for range command.MfaChallengeAttempts + 1 {
		for _, presented := range []command.DeviceToken{"", other} {
			if _, err := r.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: required.Challenge.Token, Code: code, DeviceToken: presented}); !errors.Is(err, command.ErrMfaChallengeExpired) {
				t.Fatalf("a wrong browser's second step: %v, want ErrMfaChallengeExpired", err)
			}
		}
	}
	if got := r.strikes.total(); got != before {
		t.Fatalf("the challenge counted %d code attempts for wrong-browser steps, want %d", got-before, 0)
	}
	if _, err := r.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: required.Challenge.Token, Code: code, DeviceToken: token}); err != nil {
		t.Fatalf("the browser's own second step after the refused ones: %v", err)
	}
}

// A step the browser fails spends nothing: neither the challenge's attempt nor the person's MFA budget (F7
// re-review N4). Twelve wrong-browser second steps leave the person's budget as the password step left it.
func TestKnownBrowser_AWrongBrowserSecondStepSpendsNoneOfThePersonsMfaBudget(t *testing.T) {
	t.Parallel()
	budget := &mfaBudget{allow: 100}
	r := knownRigOver(t, newMfaRigWithBudget(t, false, budget))
	token := r.firstDeviceToken(t)
	_, err := r.handler.Handle(t.Context(), command.LoginCommand{Email: r.p.Email(), Password: knownPassword, DeviceLabel: "unit", DeviceToken: token})
	var required *command.MfaRequiredError
	if !errors.As(err, &required) {
		t.Fatalf("the password step answered %v, want the second step", err)
	}
	r.advance(time.Minute)
	code := codeAt(t, r.secret, *r.clock)
	other := command.DeviceToken(r.issuer.IssueDeviceToken(r.p.Email(), mustDeviceID(t)))
	spent := func() int {
		budget.mu.Lock()
		defer budget.mu.Unlock()
		return len(budget.people)
	}
	before := spent()
	for range command.MfaChallengeAttempts + 1 {
		for _, presented := range []command.DeviceToken{"", other} {
			if _, err := r.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: required.Challenge.Token, Code: code, DeviceToken: presented}); !errors.Is(err, command.ErrMfaChallengeExpired) {
				t.Fatalf("a wrong browser's second step: %v, want ErrMfaChallengeExpired", err)
			}
		}
	}
	if got := spent(); got != before {
		t.Fatalf("the person's MFA budget was spent %d times by wrong-browser steps, want 0", got-before)
	}
	if _, err := r.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: required.Challenge.Token, Code: code, DeviceToken: token}); err != nil {
		t.Fatalf("the browser's own second step after the refused ones: %v", err)
	}
}
