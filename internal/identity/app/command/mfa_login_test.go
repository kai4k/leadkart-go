package command_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Staff two-step sign-in (production lane Task 14): the command layer over per-aggregate fakes.
// The wire, the lockout counts and the modes are proven end to end in cmd/api
// (mfa_login_integration_test.go).

// mfaRig is the login rig with its second factor wired (optional mode) over fakes.
type mfaRig struct {
	wiredLoginRig
	factors *mfatest.FakeRepository
	codes   *mfatest.FakeCodeCounts
	events  *sentEvents
	strikes *fakeStrikes
}

func newMfaRig(t *testing.T, required bool) mfaRig {
	t.Helper()
	return newMfaRigWithBudget(t, required, &mfaBudget{allow: 100})
}

// newMfaRigWithBudget is newMfaRig over the per-person MFA budget given.
func newMfaRigWithBudget(t *testing.T, required bool, attempts command.MfaAttemptSpender) mfaRig {
	t.Helper()
	events := &sentEvents{}
	return newMfaRigWith(t, required, attempts, events, events, command.MfaSettings{}, nil)
}

// newMfaRigWith is the rig over the enqueuer given (which writes to events), with the optional settings of base
// (the logger and the request id source) carried over.
func newMfaRigWith(t *testing.T, required bool, attempts command.MfaAttemptSpender, enqueuer command.MfaEventEnqueuer, events *sentEvents, base command.MfaSettings, wrap func(mfa.Repository) mfa.Repository, persons ...func(person.Repository) person.Repository) mfaRig {
	t.Helper()
	codes := mfatest.NewFakeCodeCounts()
	strikes := newFakeStrikes()
	rig := newLoginRigOver(t, codeCountUoW{codes}, persons...)
	factors := mfatest.NewFakeRepository()
	var held mfa.Repository = factors
	if wrap != nil {
		held = wrap(factors)
	}
	rig.handler = rig.handler.WithMfa(command.MfaSettings{
		Log: logOr(base.Log), RequestID: base.RequestID,
		Factors: held, Box: testBox, Required: required, Events: enqueuer,
		Attempts: attempts, Codes: codes, Strikes: strikes,
		NewFactorID: func() mfa.ID { return mfa.ID(ids.NewV7().String()) }, Rand: rand.Reader,
	})
	return mfaRig{wiredLoginRig: rig, factors: factors, codes: codes, events: events, strikes: strikes}
}

// codeCountUoW is a unit of work whose rollback the code counts see: what a refused transaction did to them is
// undone, as Postgres undoes it (the other fakes write nothing a refused code attempt must undo).
type codeCountUoW struct{ codes *mfatest.FakeCodeCounts }

func (u codeCountUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	restore := u.codes.Snapshot()
	err := fn(ctx)
	if err != nil {
		restore()
	}
	return err
}

// seedConfirmedFactor gives personID a confirmed factor whose last used step is two minutes before
// testNow, and answers its base32 secret.
func seedConfirmedFactor(t *testing.T, factors *mfatest.FakeRepository, personID string) string {
	t.Helper()
	secret := []byte("0123456789abcdefghij")
	b32 := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
	past := testNow.Add(-2 * time.Minute)
	f, err := mfa.NewFactor(mfa.ID(ids.NewV7().String()), personID, "", secret, testBox, past)
	if err != nil {
		t.Fatalf("NewFactor: %v", err)
	}
	if err := f.Confirm(codeAt(t, b32, past), testBox, past); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	if err := factors.Add(t.Context(), f); err != nil {
		t.Fatalf("Add: %v", err)
	}
	return b32
}

func codeAt(t *testing.T, b32 string, at time.Time) string {
	t.Helper()
	code, err := totp.GenerateCodeCustom(b32, at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatalf("totp: %v", err)
	}
	return code
}

// mfaBudget is the per-person MFA budget over a count: allow spends, then refuses with a 7 s wait;
// err fails every spend. It records each spend's person and clock.
type mfaBudget struct {
	mu     sync.Mutex
	allow  int
	err    error
	people []string
	at     []time.Time
}

func (b *mfaBudget) Spend(_ context.Context, personID string, now time.Time) (bool, time.Duration, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.people, b.at = append(b.people, personID), append(b.at, now)
	if b.err != nil {
		return false, 0, b.err
	}
	b.allow--
	return b.allow >= 0, 7 * time.Second, nil
}

// Round 2 item 2: the MFA routes spend the person's budget in the shared store (never in process),
// at the handler's clock; a spent budget answers the wait; a store that cannot answer refuses the
// attempt (fail closed: no code is checked unbudgeted).
func TestMfaLogin_TheAttemptBudgetIsThePersonsSharedBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		budget *mfaBudget
		want   func(error) bool
	}{
		{"spent", &mfaBudget{allow: 0}, func(err error) bool {
			var tooMany *signin.TooManyAttemptsError
			return errors.As(err, &tooMany) && tooMany.RetryAfter == 7*time.Second
		}},
		{"unanswered", &mfaBudget{err: errors.New("db down")}, func(err error) bool {
			var tooMany *signin.TooManyAttemptsError
			return err != nil && !errors.As(err, &tooMany)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newMfaRigWithBudget(t, false, tc.budget)
			const plain = "correct horse battery staple"
			p := newTestPerson(t)
			tn := newTenantWithSlug(t, "acme")
			seedLoginCandidate(t, rig.wiredLoginRig, p, activeMembership(t, p, tn), plain)
			if err := rig.tenants.Add(t.Context(), tn); err != nil {
				t.Fatalf("tenants.Add: %v", err)
			}
			secret := seedConfirmedFactor(t, rig.factors, p.ID().String())
			_, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "unit"})
			var required *command.MfaRequiredError
			if !errors.As(err, &required) {
				t.Fatalf("Handle: %v, want mfa_required", err)
			}

			_, err = rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: required.Challenge.Token, Code: codeAt(t, secret, testNow)})

			if !tc.want(err) {
				t.Fatalf("the right code over a %s budget: %v", tc.name, err)
			}
			if !slices.Equal(tc.budget.people, []string{p.ID().String()}) || !tc.budget.at[0].Equal(testNow) {
				t.Fatalf("spent %v at %v, want the person once at the handler's clock", tc.budget.people, tc.budget.at)
			}
			if fams, _ := rig.families.ListActiveForPerson(t.Context(), p.ID()); len(fams) != 0 {
				t.Fatalf("%d sessions, want none (the code was never checked)", len(fams))
			}
		})
	}
}

func TestMfaLoginHandler_AnEnrolledPersonIsAskedThenSignsInWithTheCode(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, false)
	const plain = "correct horse battery staple"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	seedLoginCandidate(t, rig.wiredLoginRig, p, activeMembership(t, p, tn), plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	secret := seedConfirmedFactor(t, rig.factors, p.ID().String())

	_, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "unit"})
	var required *command.MfaRequiredError
	if !errors.As(err, &required) || required.Enrol || required.Challenge.Token == "" {
		t.Fatalf("Handle: %v, want mfa_required with a challenge", err)
	}
	if fams, _ := rig.families.ListActiveForPerson(t.Context(), p.ID()); len(fams) != 0 {
		t.Fatalf("%d sessions before the second factor, want none", len(fams))
	}

	wrong := command.MfaLoginCommand{Token: required.Challenge.Token, Code: "000000"}
	_, err = rig.handler.NewMfaLogin().Handle(t.Context(), wrong)
	var invalid *command.MfaCodeInvalidError
	if !errors.As(err, &invalid) || invalid.AttemptsLeft != 8 {
		t.Fatalf("a wrong code: %v, want mfa_code_invalid with 8 attempts left", err)
	}

	res, err := rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: required.Challenge.Token, Code: codeAt(t, secret, testNow)})
	if err != nil {
		t.Fatalf("the right code: %v", err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !slices.Equal(claims.Amr, []string{"pwd", "otp"}) {
		t.Fatalf("amr %v, want [pwd otp]", claims.Amr)
	}
	fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
	if err != nil || len(fams) != 1 || !fams[0].MfaAt().Equal(testNow) {
		t.Fatalf("sessions %v (%v), want one with mfa_at at the code's time", fams, err)
	}
}

func TestMfaEnrolmentHandler_RequiredStaffEnrolAndConfirm(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, true)
	const plain = "correct horse battery staple"
	p := newUUIDPerson(t)
	tn := newTenantWithSlug(t, "platform")
	rig.router.slugs = map[tenancy.ID]string{tn.ID(): tenancy.PlatformSlug}
	seedLoginCandidate(t, rig.wiredLoginRig, p, activeMembership(t, p, tn), plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}

	_, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "unit"})
	var required *command.MfaRequiredError
	if !errors.As(err, &required) || !required.Enrol {
		t.Fatalf("Handle: %v, want mfa_enrolment_required", err)
	}
	first, err := rig.handler.NewMfaEnrolment().Handle(t.Context(), required.Challenge.Token)
	if err != nil {
		t.Fatalf("enrolment: %v", err)
	}
	again, err := rig.handler.NewMfaEnrolment().Handle(t.Context(), required.Challenge.Token)
	if err != nil || again != first {
		t.Fatalf("enrolment again: %+v (%v), want the same factor %+v", again, err, first)
	}
	out, err := rig.handler.NewMfaEnrolmentConfirm().Handle(t.Context(), command.MfaEnrolmentConfirmCommand{
		Token: required.Challenge.Token, Code: codeAt(t, first.Secret, testNow),
	})
	if err != nil {
		t.Fatalf("confirmation: %v", err)
	}
	if len(out.RecoveryCodes) != mfa.RecoveryCodeCount || out.Session == nil || out.Choice != nil {
		t.Fatalf("confirmation %+v, want ten codes and a session", out)
	}
	if len(rig.events.got) != 1 {
		t.Fatalf("events %v, want one enrolment", rig.events.got)
	}
	if e, ok := rig.events.got[0].(integrationevents.MfaEnrolledV1); !ok || !e.AtSignIn || e.PersonID.String() != p.ID().String() {
		t.Fatalf("event %+v, want the person's enrolment at sign-in", rig.events.got[0])
	}
}

func TestMfaHandlers_AnUnverifiableChallengeHasExpired(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, true)
	if _, err := rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: "not-a-token", Code: "123456"}); !errors.Is(err, command.ErrMfaChallengeExpired) {
		t.Fatalf("login mfa: %v, want ErrMfaChallengeExpired", err)
	}
	if _, err := rig.handler.NewMfaEnrolment().Handle(t.Context(), "not-a-token"); !errors.Is(err, command.ErrMfaChallengeExpired) {
		t.Fatalf("enrolment: %v, want ErrMfaChallengeExpired", err)
	}
	if _, err := rig.handler.NewMfaEnrolmentConfirm().Handle(t.Context(), command.MfaEnrolmentConfirmCommand{Token: "x", Code: "123456"}); !errors.Is(err, command.ErrMfaChallengeExpired) {
		t.Fatalf("confirmation: %v, want ErrMfaChallengeExpired", err)
	}
}

// newUUIDPerson is newTestPerson under a UUID id (the MFA events carry the person as a UUID).
func newUUIDPerson(t *testing.T) *person.Person {
	t.Helper()
	addr, err := email.New("staff@example.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	p, err := person.New(person.ID(ids.NewV7().String()), addr, "Staff", "Member", testNow)
	if err != nil {
		t.Fatalf("person.New: %v", err)
	}
	return p
}

// testBox is the MFA keyring of the command tests.
var testBox = mfatest.NewFakeBox("k1")

// fakeStrikes is the shared challenge counter (command.MfaChallengeStrikes) in memory: one count and
// one spend per challenge, as the identity.mfa_challenges row keeps them.
type fakeStrikes struct {
	mu    sync.Mutex
	n     map[string]int
	spent map[string]bool
}

func newFakeStrikes() *fakeStrikes {
	return &fakeStrikes{n: map[string]int{}, spent: map[string]bool{}}
}

func (f *fakeStrikes) Strike(_ context.Context, jti, _ string, _ time.Time) (int, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n[jti]++
	return f.n[jti], f.spent[jti], nil
}

// total is every code attempt counted on any challenge.
func (f *fakeStrikes) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.n {
		n += c
	}
	return n
}

func (f *fakeStrikes) Spend(_ context.Context, jti string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.spent[jti] || f.n[jti] == 0 {
		return false, nil
	}
	f.spent[jti] = true
	return true, nil
}

// logOr is the logger given, or one that discards (the rigs that do not read the log).
func logOr(l *slog.Logger) *slog.Logger {
	if l != nil {
		return l
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// The password-work gate bounds each sign-in per PERSON, never per address (owner rule
// 2026-11-29): the login names the canonical email to the gate before it takes a slot,
// for a known and an unknown address alike (no existence oracle), so one person's checks
// queue behind each other while forty people behind one address only share the pool.
func TestLogin_TheGateIsAskedPerPersonNotPerAddress(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	const plain = "correct horse battery staple"
	known := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	seedLoginCandidate(t, rig, known, activeMembership(t, known, tn), plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}

	gate := argon2.NewGate(16, time.Second, argon2.WithPerPerson(1), argon2.WithMaxWaiting(0))
	var seen []string
	h := rig.handler.WithGateAcquire(func(ctx context.Context) (func(), error) {
		// Probe the gate with the login's own context: a second check of the same person
		// while this one holds its slot is refused (no line here), another person's is not.
		release, err := gate.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		second, again := gate.Acquire(ctx)
		if again == nil {
			second()
			seen = append(seen, "unbounded")
		} else {
			seen = append(seen, "bounded")
		}
		return release, nil
	})

	unknown, _ := email.New("nobody-ever@example.test")
	office := argon2.WithClient(t.Context(), "198.51.100.1")
	for _, addr := range []email.Address{known.Email(), unknown} {
		_, _ = h.Handle(office, command.LoginCommand{Email: addr, Password: plain, DeviceLabel: "d"})
	}
	if len(seen) != 2 || seen[0] != "bounded" || seen[1] != "bounded" {
		t.Fatalf("the gate saw %v, want both sign-ins (known and unknown) bounded per person", seen)
	}

	// Two different people from the one office address each get a slot at once.
	release, err := gate.Acquire(argon2.WithPerson(office, "someone-else"))
	if err != nil {
		t.Fatalf("another person from the same address: %v", err)
	}
	release()
}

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
		PersonID: r.p.ID(), LoginID: memberid.ID(claims.MembershipID), FamilyID: refreshtoken.FamilyID(claims.FamilyID),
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
		PersonID: r.p.ID(), LoginID: memberid.ID(claims.MembershipID), FamilyID: refreshtoken.FamilyID(claims.FamilyID), Device: res.DeviceToken,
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

// Round 3, M-F. The writers of a person's second factor, traced:
//   - the sign-in enrolment's confirmation (pending to live),
//   - the replacement's confirmation (the held factor revoked and the new one live, one transaction),
//   - the operator's reset (revoked; it also rotates every login's stamp, which evicts the guard),
//   - not writers of liveness: the reseal (a key moves), a TOTP step or recovery code spent, the codes
//     regenerated.
//
// The cached session guard carries "holds a second factor", so every liveness change must reach it. The
// repository every writer goes through is wrapped with a hook ([mfa.WithLivenessHook]); the Postgres wiring
// points the hook at the guard's eviction on commit.

// heard records the people a liveness hook named.
type heard struct {
	mu     sync.Mutex
	people []string
}

func (h *heard) hook(_ context.Context, personID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.people = append(h.people, personID)
}

func (h *heard) count(personID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, p := range h.people {
		if p == personID {
			n++
		}
	}
	return n
}

// hookedRig is the MFA rig whose factors every writer reaches through the liveness hook.
func hookedRig(t *testing.T, required bool) (mfaRig, *heard) {
	t.Helper()
	h := &heard{}
	events := &sentEvents{}
	rig := newMfaRigWith(t, required, &mfaBudget{allow: 100}, events, events, command.MfaSettings{},
		func(r mfa.Repository) mfa.Repository { return mfa.WithLivenessHook(r, h.hook) })
	return rig, h
}

func TestMfaWriters_EnrolmentConfirmedAtSignInEvictsTheGuard(t *testing.T) {
	t.Parallel()
	rig, h := hookedRig(t, true)
	p := newUUIDPerson(t)
	tn := newTenantWithSlug(t, tenancy.PlatformSlug)
	rig.router.slugs = map[tenancy.ID]string{tn.ID(): tenancy.PlatformSlug}
	seedLoginCandidate(t, rig.wiredLoginRig, p, activeMembership(t, p, tn), staffPassword)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	ch := rig.passwordStep(t, p.ID())
	started, err := rig.handler.NewMfaEnrolment().Handle(t.Context(), ch.Challenge.Token)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if got := h.count(p.ID().String()); got != 0 {
		t.Fatalf("a pending factor reached the guard (%d times)", got)
	}
	if _, err := rig.handler.NewMfaEnrolmentConfirm().Handle(t.Context(), command.MfaEnrolmentConfirmCommand{Token: ch.Challenge.Token, Code: codeAt(t, started.Secret, *rig.clock)}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if got := h.count(p.ID().String()); got != 1 {
		t.Fatalf("the confirmation reached the guard %d times, want 1", got)
	}
}

func TestMfaWriters_ReplacementConfirmedEvictsTheGuard(t *testing.T) {
	t.Parallel()
	rig, h := hookedRig(t, true)
	s, _, _ := signedInAt(t, rig, tenancy.PlatformSlug)
	before := h.count(s.PersonID.String())
	s.StepUpAt = testNow
	started, err := rig.handler.NewMeMfaEnrolment().Handle(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.count(s.PersonID.String()); got != before {
		t.Fatalf("starting a replacement reached the guard (%d, was %d)", got, before)
	}
	if _, err := rig.handler.NewMeMfaEnrolmentConfirm().Handle(t.Context(), command.MeMfaEnrolmentConfirmCommand{Session: s, Code: codeAt(t, started.Secret, testNow)}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if got := h.count(s.PersonID.String()); got <= before {
		t.Fatalf("the replacement's confirmation reached the guard %d times (was %d), want at least once", got, before)
	}
}

// What does not change whether a person holds a live factor does not evict: a code spent.
func TestMfaWriters_AWriteThatLeavesLivenessAloneEvictsNothing(t *testing.T) {
	t.Parallel()
	rig, h := hookedRig(t, false)
	s, _, secret := signedInWithFactor(t, rig)
	before := h.count(s.PersonID.String())
	ch := rig.passwordStep(t, s.PersonID)
	if _, err := rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: ch.Challenge.Token, Code: codeAt(t, secret, testNow.Add(mfa.Period))}); err != nil {
		t.Fatalf("a sign-in: %v", err)
	}
	if got := h.count(s.PersonID.String()); got != before {
		t.Fatalf("spending a code reached the guard (%d, was %d)", got, before)
	}
}

// Final review fix wave (production lane B): replacement keeps the held factor until the new one is
// confirmed (sec2 I-1), self enrolment is staff only and needs a step-up proven with the held factor
// on both legs (sec2 I-2). The code lock (sec2 I-3, replaced by round 4) is in mfa_lock_escalation_test.go.

const staffPassword = "correct horse battery staple"

// staffWithFactor is a platform member signed in with their confirmed factor at testNow (required
// mode), answering the session, the factor's secret and the person.
func staffWithFactor(t *testing.T) (mfaRig, command.SignedInSession, string) {
	t.Helper()
	rig := newMfaRig(t, true)
	s, _, secret := signedInAt(t, rig, tenancy.PlatformSlug)
	if !s.Platform {
		t.Fatal("the session is not a platform member's")
	}
	return rig, s, secret
}

func (rig mfaRig) passwordStep(t *testing.T, who person.ID) *command.MfaRequiredError {
	t.Helper()
	p, err := rig.persons.GetByID(t.Context(), who)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: staffPassword, DeviceLabel: "unit"})
	var required *command.MfaRequiredError
	if !errors.As(err, &required) {
		t.Fatalf("password step: %v, want a second-factor challenge", err)
	}
	return required
}

// sec2 I-1: an abandoned replacement leaves the held factor live: the next password-only sign-in is
// asked for that factor (never mfa_enrolment_required, which would let a password holder enrol their
// own) and the old authenticator still signs in.
func TestMeMfaReplacement_AbandonedKeepsTheHeldFactor(t *testing.T) {
	t.Parallel()
	rig, s, secret := staffWithFactor(t)
	held, err := rig.factors.GetLive(t.Context(), s.PersonID.String())
	if err != nil {
		t.Fatal(err)
	}
	s.StepUpAt = testNow
	if _, err := rig.handler.NewMeMfaEnrolment().Handle(t.Context(), s); err != nil {
		t.Fatalf("start a replacement: %v", err)
	}
	if live, err := rig.factors.GetLive(t.Context(), s.PersonID.String()); err != nil || live.ID() != held.ID() {
		t.Fatalf("live factor after the start: %v (%v), want the held one", live, err)
	}
	ch := rig.passwordStep(t, s.PersonID)
	if ch.Enrol {
		t.Fatal("an abandoned replacement made the sign-in ask for an enrolment")
	}
	if _, err := rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{
		Token: ch.Challenge.Token, Code: codeAt(t, secret, testNow.Add(mfa.Period)),
	}); err != nil {
		t.Fatalf("the held authenticator after an abandoned replacement: %v", err)
	}
}

// sec2 I-1, I-2: a stolen session without a step-up can neither start nor confirm a replacement.
func TestMeMfaReplacement_NeedsAStepUpToStartAndToConfirm(t *testing.T) {
	t.Parallel()
	rig, s, _ := staffWithFactor(t)
	stolen := s // the same session, no step-up
	if _, err := rig.handler.NewMeMfaEnrolment().Handle(t.Context(), stolen); !errors.Is(err, command.ErrStepUpRequired) {
		t.Fatalf("start without a step-up: %v, want ErrStepUpRequired", err)
	}
	s.StepUpAt = testNow
	started, err := rig.handler.NewMeMfaEnrolment().Handle(t.Context(), s)
	if err != nil {
		t.Fatalf("start after a step-up: %v", err)
	}
	if _, err := rig.handler.NewMeMfaEnrolmentConfirm().Handle(t.Context(), command.MeMfaEnrolmentConfirmCommand{
		Session: stolen, Code: codeAt(t, started.Secret, testNow),
	}); !errors.Is(err, command.ErrStepUpRequired) {
		t.Fatalf("confirm without a step-up: %v, want ErrStepUpRequired", err)
	}
	old := s
	old.StepUpAt = testNow.Add(-mfa.StepUpFreshFor - time.Second)
	if _, err := rig.handler.NewMeMfaEnrolmentConfirm().Handle(t.Context(), command.MeMfaEnrolmentConfirmCommand{
		Session: old, Code: codeAt(t, started.Secret, testNow),
	}); !errors.Is(err, command.ErrStepUpRequired) {
		t.Fatalf("confirm after a stale step-up: %v, want ErrStepUpRequired", err)
	}
	beforeFactor := s
	beforeFactor.StepUpAt = testNow.Add(-3 * time.Minute) // before the held factor was confirmed
	if _, err := rig.handler.NewMeMfaEnrolment().Handle(t.Context(), beforeFactor); !errors.Is(err, command.ErrStepUpRequired) {
		t.Fatalf("a step-up older than the held factor: %v, want ErrStepUpRequired", err)
	}
}

// sec2 I-1, M-10: the confirmation revokes the held factor in its own transaction, tells the person,
// and ends their other sessions; this one stays.
func TestMeMfaReplacement_ConfirmationRevokesTheHeldFactorAndEndsOtherSessions(t *testing.T) {
	t.Parallel()
	rig, s, _ := staffWithFactor(t)
	held, _ := rig.factors.GetLive(t.Context(), s.PersonID.String())
	// Another session of the person, in another company.
	seedFamilyIn(t, rig.families, s.PersonID, tenancy.ID(ids.NewV7().String()))
	if fams, _ := rig.families.ListActiveForPerson(t.Context(), s.PersonID); len(fams) != 2 {
		t.Fatalf("%d active sessions before the replacement, want two", len(fams))
	}
	s.StepUpAt = testNow
	started, err := rig.handler.NewMeMfaEnrolment().Handle(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	rig.events.got = nil
	codes, err := rig.handler.NewMeMfaEnrolmentConfirm().Handle(t.Context(), command.MeMfaEnrolmentConfirmCommand{
		Session: s, Code: codeAt(t, started.Secret, testNow),
	})
	if err != nil || len(codes) != mfa.RecoveryCodeCount {
		t.Fatalf("confirm: %d codes, %v", len(codes), err)
	}
	live, err := rig.factors.GetLive(t.Context(), s.PersonID.String())
	if err != nil || live.ID() == held.ID() {
		t.Fatalf("live factor %v (%v), want the new one", live, err)
	}
	if _, err := rig.factors.GetPending(t.Context(), s.PersonID.String()); !errors.Is(err, mfa.ErrFactorNotFound) {
		t.Fatalf("a pending factor after the confirmation: %v", err)
	}
	var told bool
	for _, e := range rig.events.got {
		if en, ok := e.(integrationevents.MfaEnrolledV1); ok && !en.AtSignIn && en.NotifyMembershipID == s.LoginID.String() {
			told = true
		}
	}
	if !told {
		t.Fatalf("events %v, want the enrolment from Security naming the session's inbox", rig.events.got)
	}
	fams, err := rig.families.ListActiveForPerson(t.Context(), s.PersonID)
	if err != nil || len(fams) != 1 || fams[0].ID() != s.FamilyID {
		t.Fatalf("active sessions %v (%v), want only this one", fams, err)
	}
}

// sec2 I-2: self enrolment is staff only (spec call 8: offered to nobody else), and in optional mode a
// person with no factor cannot step up, so nothing enrols from Security.
func TestMeMfaEnrolment_OfferedOnlyToStaffWithAFactor(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, false)
	s, _, _ := signedInWithFactor(t, rig) // a company member who holds a factor
	s.StepUpAt = testNow
	if _, err := rig.handler.NewMeMfaEnrolment().Handle(t.Context(), s); !errors.Is(err, command.ErrMfaNotOffered) {
		t.Fatalf("a company member's enrolment: %v, want ErrMfaNotOffered", err)
	}
	if _, err := rig.handler.NewMeMfaEnrolmentConfirm().Handle(t.Context(), command.MeMfaEnrolmentConfirmCommand{Session: s, Code: "123456"}); !errors.Is(err, command.ErrMfaNotOffered) {
		t.Fatalf("a company member's confirmation: %v, want ErrMfaNotOffered", err)
	}
	staff := command.SignedInSession{PersonID: newUUIDPerson(t).ID(), Platform: true, StepUpAt: testNow}
	if _, err := rig.handler.NewMeMfaEnrolment().Handle(t.Context(), staff); !errors.Is(err, command.ErrMfaNotOffered) {
		t.Fatalf("an unenrolled staff member in optional: %v, want ErrMfaNotOffered", err)
	}
}

// The enrolment start takes the person row before it writes: the new factor references the person,
// and a guarded change holding the person exclusively goes on to write factor and sign-in rows.
func TestMfaEnrolment_StartLocksThePersonBeforeItAddsTheFactor(t *testing.T) {
	t.Parallel()
	var order []string
	events := &sentEvents{}
	rig := newMfaRigWith(t, true, &mfaBudget{allow: 100}, events, events, command.MfaSettings{},
		func(f mfa.Repository) mfa.Repository { return orderedFactors{f, &order} },
		func(p person.Repository) person.Repository { return orderedPersons{p, &order} })
	p := newUUIDPerson(t)
	tn := newTenantWithSlug(t, "platform")
	rig.router.slugs = map[tenancy.ID]string{tn.ID(): tenancy.PlatformSlug}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig.wiredLoginRig, p, m, staffPassword)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	ch := rig.passwordStep(t, p.ID())
	order = nil
	if _, err := rig.handler.NewMfaEnrolment().Handle(t.Context(), ch.Challenge.Token); err != nil {
		t.Fatalf("enrolment: %v", err)
	}
	if want := []string{"person", "factor"}; !slices.Equal(order, want) {
		t.Fatalf("enrolment locked and wrote %v, want %v", order, want)
	}
}

type orderedFactors struct {
	mfa.Repository
	order *[]string
}

func (f orderedFactors) Add(ctx context.Context, factor *mfa.Factor) error {
	*f.order = append(*f.order, "factor")
	return f.Repository.Add(ctx, factor)
}

// sec2 M-7: the enrolment start rechecks the challenge: a password changed since it was issued spends it.
func TestMfaEnrolment_StartRechecksTheChallenge(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, true)
	p := newUUIDPerson(t)
	tn := newTenantWithSlug(t, "platform")
	rig.router.slugs = map[tenancy.ID]string{tn.ID(): tenancy.PlatformSlug}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig.wiredLoginRig, p, m, staffPassword)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	ch := rig.passwordStep(t, p.ID())
	if err := rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.RotateSecurityStamp("password_changed", person.NewSecurityStamp(ids.NewV7()), testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.handler.NewMfaEnrolment().Handle(t.Context(), ch.Challenge.Token); !errors.Is(err, command.ErrMfaChallengeExpired) {
		t.Fatalf("enrolment on a stale challenge: %v, want ErrMfaChallengeExpired", err)
	}
	if _, err := rig.factors.GetPending(t.Context(), p.ID().String()); !errors.Is(err, mfa.ErrFactorNotFound) {
		t.Fatalf("a stale challenge created a factor: %v", err)
	}
}

// Round 3, M-E: regenerating the recovery codes asks what replacing the authenticator asks: a step-up in the last
// 5 minutes proven with the factor held now (so a step-up made with a factor since replaced does not count), whether
// by its code or by a recovery code (both write the same step-up time).
func TestMfaRecoveryCodes_NeedAStepUpProvenWithTheHeldFactor(t *testing.T) {
	t.Parallel()
	rig, s, _ := staffWithFactor(t)
	regenerate := func(at time.Time) error {
		in := s
		in.StepUpAt = at
		_, err := rig.handler.NewMfaRecoveryCodes().Handle(t.Context(), in)
		return err
	}
	if err := regenerate(testNow.Add(-mfa.StepUpFreshFor - time.Second)); !errors.Is(err, command.ErrStepUpRequired) {
		t.Fatalf("a stale step-up: %v, want ErrStepUpRequired", err)
	}
	if err := regenerate(testNow.Add(-3 * time.Minute)); !errors.Is(err, command.ErrStepUpRequired) { // before the held factor was confirmed
		t.Fatalf("a step-up older than the held factor: %v, want ErrStepUpRequired", err)
	}
	if err := regenerate(testNow); err != nil {
		t.Fatalf("a step-up with the held factor: %v", err)
	}
}

// Round 4 (production lane B; NIST 800-63B §5.2.2): the wrong codes of a person's held factor are counted
// until a right one, with no window, whichever route or code kind they come by; every tenth locks the codes
// (15 minutes, doubling per lock to a day) and is told once. The password's own lock stays flat.

const wrongCode = "000000"

func lockoutNotices(rig mfaRig) []integrationevents.MfaCodeLockoutV1 {
	var out []integrationevents.MfaCodeLockoutV1
	for _, e := range rig.events.got {
		if l, ok := e.(integrationevents.MfaCodeLockoutV1); ok {
			out = append(out, l)
		}
	}
	return out
}

// holder is a signed-in person who holds a factor: the session a step-up needs, and the factor's secret.
type holder struct {
	mfaRig
	s      command.SignedInSession
	claims *jwt.Claims
	secret string
}

func newHolder(t *testing.T) holder {
	t.Helper()
	return holderOf(t, newMfaRig(t, false))
}

func holderOf(t *testing.T, rig mfaRig) holder {
	t.Helper()
	s, claims, secret := signedInWithFactor(t, rig)
	return holder{mfaRig: rig, s: s, claims: claims, secret: secret}
}

func (h holder) wait(d time.Duration) { *h.clock = h.clock.Add(d) }

// stepUp gives code on the session; signIn gives it after a right password.
func (h holder) stepUp(t *testing.T, code string) error {
	t.Helper()
	_, err := h.handler.NewStepUp().Handle(t.Context(), command.StepUpCommand{Session: h.s, Claims: *h.claims, Code: code})
	return err
}

func (h holder) signIn(t *testing.T, code string) error {
	t.Helper()
	ch := h.passwordStep(t, h.s.PersonID)
	_, err := h.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: ch.Challenge.Token, Code: code})
	return err
}

// rightCode is the factor's code at the rig's clock, which a test has moved past the last one used.
func (h holder) rightCode(t *testing.T) string {
	t.Helper()
	return codeAt(t, h.secret, *h.clock)
}

// wrongStepUps gives n wrong codes 16 minutes apart, so the login's own 15-minute window never fills, and
// wants each answered as a wrong code.
func (h holder) wrongStepUps(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		h.wait(login.StandardLockoutPolicy().Window + time.Minute)
		wantWrongCode(t, h.stepUp(t, wrongCode), "wrong code %d of %d", i+1, n)
	}
}

func wantWrongCode(t *testing.T, err error, what string, args ...any) int {
	t.Helper()
	var bad *command.MfaCodeInvalidError
	if !errors.As(err, &bad) {
		t.Fatalf(what+": %v, want mfa_code_invalid", append(args, err)...)
	}
	return bad.AttemptsLeft
}

func wantLockedFor(t *testing.T, h holder, err error, d time.Duration, what string) {
	t.Helper()
	if !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("%s: %v, want the lock", what, err)
	}
	if got := command.LockedUntilFromError(err).Sub(*h.clock); got != d {
		t.Fatalf("%s: locked for %v, want %v", what, got, d)
	}
}

// The attack round 3 let through: nine codes, wait the window out, repeat.
func TestMfaCodes_WaitingTheWindowOutStillLocksAtTheTenthWrongCode(t *testing.T) {
	t.Parallel()
	h := newHolder(t)
	for i, want := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour} {
		for j := range 9 {
			wantWrongCode(t, h.stepUp(t, wrongCode), "cycle %d, code %d", i, j)
		}
		h.wait(16 * time.Minute)
		wantLockedFor(t, h, h.stepUp(t, wrongCode), want, "the tenth wrong code, 16 minutes later")
		got := lockoutNotices(h.mfaRig)
		if len(got) != i+1 || got[i].Streak != i+1 || !got[i].LockedUntil.Equal(h.clock.Add(want)) ||
			got[i].NotifyMembershipID != h.s.LoginID.String() {
			t.Fatalf("notices %+v, want one per lock, the last for %v told to the session's login", got, want)
		}
		h.wait(want + time.Minute)
	}
}

// Wrong passwords alone never move the code count: an email address is not enough to lock its person out for
// longer than the standard pause.
func TestMfaCodes_WrongPasswordsAloneStayAtTheFlatLockWithoutANotice(t *testing.T) {
	t.Parallel()
	h := newHolder(t)
	p, err := h.persons.GetByID(t.Context(), h.s.PersonID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 30 {
		h.wait(31 * time.Minute)
		// nine failures counted as the password step counts them, without their hashing; the tenth is the real step
		for range person.MaxFailedLogins - 1 {
			if _, err := h.logins.UpdateByIDsOnFailedLogins(t.Context(), []memberid.ID{h.s.LoginID}, login.StandardLockoutPolicy(), *h.clock); err != nil {
				t.Fatal(err)
			}
		}
		_, err := h.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "not the password", DeviceLabel: "unit"})
		wantLockedFor(t, h, err, 15*time.Minute, "a wrong-password lock")
		if got := lockoutNotices(h.mfaRig); len(got) != 0 {
			t.Fatalf("lock %d: notices %+v, want none", i+1, got)
		}
	}
	h.wait(31 * time.Minute)
	wantWrongCode(t, h.stepUp(t, wrongCode), "the first wrong code after thirty password locks")
}

func TestMfaCodes_ARightCodeAtNineteenStartsTheCountAgain(t *testing.T) {
	t.Parallel()
	h := newHolder(t)
	h.wrongStepUps(t, 9)
	h.wait(16 * time.Minute)
	wantLockedFor(t, h, h.stepUp(t, wrongCode), 15*time.Minute, "the tenth")
	h.wrongStepUps(t, 9) // nineteen
	h.wait(16 * time.Minute)
	if err := h.signIn(t, h.rightCode(t)); err != nil {
		t.Fatalf("the right code at nineteen: %v", err)
	}
	if got := lockoutNotices(h.mfaRig); len(got) != 1 {
		t.Fatalf("notices %+v, want the tenth code's alone: a right code trips no lock that stands", got)
	}
	h.wrongStepUps(t, 9)
	h.wait(16 * time.Minute)
	wantLockedFor(t, h, h.stepUp(t, wrongCode), 15*time.Minute, "the tenth after the reset (the first lock again)")
}

func TestMfaCodes_ARightCodeDuringTheLockIsRefusedAndNotCounted(t *testing.T) {
	t.Parallel()
	h := newHolder(t)
	for range 4 {
		h.wrongStepUps(t, 9)
		h.wait(16 * time.Minute)
		if err := h.stepUp(t, wrongCode); !errors.Is(err, command.ErrAccountLocked) {
			t.Fatalf("the tenth: %v, want the lock", err)
		}
		h.wait(h.codeLockLeft(t) + time.Second)
	}
	h.wrongStepUps(t, 9)
	h.wait(16 * time.Minute)
	wantLockedFor(t, h, h.stepUp(t, wrongCode), 4*time.Hour, "the fiftieth")
	h.wait(time.Hour) // the login's own lock is long over; the codes' is not
	for range 5 {     // the password step still asks for the code: it never reports the code lock
		wantLockedFor(t, h, h.signIn(t, h.rightCode(t)), 3*time.Hour, "a right code during the lock")
	}
	wantLockedFor(t, h, h.stepUp(t, h.rightCode(t)), 3*time.Hour, "a right step-up during the lock")
	h.wait(3*time.Hour + time.Second)
	if left := wantWrongCode(t, h.stepUp(t, wrongCode), "the 51st"); left != 9 {
		t.Fatalf("%d attempts left after the lock, want 9 (nothing refused was counted)", left)
	}
	if err := h.signIn(t, h.rightCode(t)); err != nil {
		t.Fatalf("the right code after the lock: %v", err)
	}
}

// codeLockLeft is how long the last lock told still lasts.
func (h holder) codeLockLeft(t *testing.T) time.Duration {
	t.Helper()
	got := lockoutNotices(h.mfaRig)
	if len(got) == 0 {
		t.Fatal("no code lock was told")
	}
	return got[len(got)-1].LockedUntil.Sub(*h.clock)
}

func TestMfaCodes_AnAdminsPasswordResetDoesNotClearTheCount(t *testing.T) {
	t.Parallel()
	h := newHolder(t)
	h.wrongStepUps(t, 9)
	h.wait(16 * time.Minute)
	l, err := h.logins.GetByID(t.Context(), h.s.LoginID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.logins.UpdateByID(t.Context(), l.Owner(), func(l *login.Login) (bool, error) {
		return true, l.ResetPasswordByAdmin(l.PasswordHash(), person.NewSecurityStamp(ids.NewV7()), "admin", h.clock.Add(24*time.Hour), *h.clock)
	}); err != nil {
		t.Fatal(err)
	}
	wantLockedFor(t, h, h.signIn(t, wrongCode), 15*time.Minute, "the tenth wrong code, after a password reset")
}

func TestMfaCodes_SignInAndStepUpTotpAndRecoveryShareTheCount(t *testing.T) {
	t.Parallel()
	h := newHolder(t)
	gives := []func(*testing.T, string) error{h.signIn, h.stepUp}
	codes := []string{wrongCode, "aaaaa-aaaaa", "not a code"}
	for i := range 9 {
		h.wait(16 * time.Minute)
		if left := wantWrongCode(t, gives[i%2](t, codes[i%3]), "code %d", i+1); left != 9-i && i > 1 { // before that the login's password counts
			t.Fatalf("code %d leaves %d, want %d: one count for every route and kind", i+1, left, 9-i)
		}
	}
	h.wait(16 * time.Minute)
	wantLockedFor(t, h, h.signIn(t, "bbbbb-bbbbb"), 15*time.Minute, "the tenth, a recovery code at sign-in")
}

// attempts_left is the smaller of the two counters' remaining attempts.
func TestMfaCodes_AttemptsLeftIsTheSmallerOfTheTwoCounters(t *testing.T) {
	t.Parallel()
	h := newHolder(t)
	if left := wantWrongCode(t, h.signIn(t, wrongCode), "the first"); left != 8 { // the password counts on the login
		t.Fatalf("%d left, want 8 (the login's)", left)
	}
	h.wrongStepUps(t, 5)
	h.wait(16 * time.Minute)
	if left := wantWrongCode(t, h.stepUp(t, wrongCode), "the seventh"); left != 3 { // the login's window restarted
		t.Fatalf("%d left, want 3 (the codes')", left)
	}
}

// The first code of a pending factor guesses nothing (whoever gives it was shown the secret): it neither counts
// nor clears, so confirming a replacement is no way to reset the count.
func TestMfaCodes_AReplacementsFirstCodeNeitherCountsNorClears(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, true)
	s, claims, secret := signedInAt(t, rig, tenancy.PlatformSlug)
	h := holder{mfaRig: rig, s: s, claims: claims, secret: secret}
	h.wrongStepUps(t, 9)
	h.wait(16 * time.Minute)
	h.s.StepUpAt = *h.clock
	started, err := h.handler.NewMeMfaEnrolment().Handle(t.Context(), h.s)
	if err != nil {
		t.Fatal(err)
	}
	confirm := func(code string) error {
		_, err := h.handler.NewMeMfaEnrolmentConfirm().Handle(t.Context(), command.MeMfaEnrolmentConfirmCommand{Session: h.s, Code: code})
		return err
	}
	wantWrongCode(t, confirm(wrongCode), "a wrong first code")
	if err := confirm(codeAt(t, started.Secret, *h.clock)); err != nil {
		t.Fatalf("the first code: %v", err)
	}
	if _, err := h.handler.NewMfaRecoveryCodes().Handle(t.Context(), h.s); err != nil {
		t.Fatalf("new recovery codes: %v", err)
	}
	wantLockedFor(t, h, h.stepUp(t, wrongCode), 15*time.Minute, "the tenth wrong code of a held factor")
}

// countedFactors counts the codes checked for real: each is one update of the factor under its row lock.
type countedFactors struct {
	mfa.Repository
	checked *int
}

func (c countedFactors) UpdateByID(ctx context.Context, id mfa.ID, fn func(*mfa.Factor) (bool, error)) error {
	*c.checked++
	return c.Repository.UpdateByID(ctx, id, fn)
}

// The best attacks the rules leave a thief with the password and a stolen session: give a code the moment one is
// taken, or stop short of ten and wait the sign-in's window out (round 3 let ~670 a day through that way). At
// most 80 codes are checked on day one, at most 10 a day after that.
func TestMfaCodes_ADayOfTheBestAttackChecksFewCodes(t *testing.T) {
	t.Parallel()
	for name, pauseAfter := range map[string]int{"the moment one is taken": 1 << 30, "nine, then the window waited out": 9} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var checked int
			events := &sentEvents{}
			h := holderOf(t, newMfaRigWith(t, false, &mfaBudget{allow: 1 << 30}, events, events, command.MfaSettings{},
				func(r mfa.Repository) mfa.Repository { return countedFactors{Repository: r, checked: &checked} }))
			h.wait(time.Hour)
			start, inARow := *h.clock, 0
			for day := 1; day <= 5; day++ {
				checked = 0
				for end := start.Add(time.Duration(day) * 24 * time.Hour); h.clock.Before(end); {
					err := h.stepUp(t, wrongCode)
					if errors.Is(err, command.ErrAccountLocked) {
						*h.clock, inARow = command.LockedUntilFromError(err).Add(time.Second), 0
						continue
					}
					wantWrongCode(t, err, "a guess")
					if inARow++; inARow == pauseAfter {
						h.wait(login.StandardLockoutPolicy().Window + time.Second)
						inARow = 0
					}
				}
				most := 10
				if day == 1 {
					most = 80
				}
				if checked > most || checked == 0 {
					t.Errorf("day %d: %d codes checked, want 1 to %d", day, checked, most)
				}
			}
		})
	}
}

// failingLockNotices is the outbox that refuses the second-factor lock notice (and only it).
type failingLockNotices struct{ *sentEvents }

func (f failingLockNotices) EnqueueInTx(ctx context.Context, ev ...integrationevents.Event) error {
	for _, e := range ev {
		if _, ok := e.(integrationevents.MfaCodeLockoutV1); ok {
			return errors.New("outbox down")
		}
	}
	return f.sentEvents.EnqueueInTx(ctx, ev...)
}

// Round 3, M-D: a lock notice that cannot be written never replaces the answer (the lock), never loses the lock
// and never skips the login lock's own announcement; the failure is logged with the request id.
func TestMfaCodes_AFailedLockNoticeNeitherReplacesTheAnswerNorLosesTheLock(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	events := &sentEvents{}
	h := holderOf(t, newMfaRigWith(t, false, &mfaBudget{allow: 100}, failingLockNotices{events}, events, command.MfaSettings{
		Log:       slog.New(slog.NewTextHandler(&logs, nil)),
		RequestID: func(context.Context) string { return "req-1234" },
	}, nil))
	for i := range 9 {
		wantWrongCode(t, h.stepUp(t, wrongCode), "code %d", i+1)
	}
	wantLockedFor(t, h, h.stepUp(t, wrongCode), 15*time.Minute, "the locking code over a failing outbox")
	if n := lockEventsOf(h.logins.Events, h.s.LoginID); n != 1 {
		t.Fatalf("%d login lock announcements, want the one the lock is owed", n)
	}
	if got := logs.String(); !strings.Contains(got, "req-1234") || !strings.Contains(got, "outbox down") {
		t.Fatalf("log %q, want the failure with the request id", got)
	}
	h.wait(16 * time.Minute) // the count stood too: nine more, then the 30-minute lock
	for i := range 9 {
		wantWrongCode(t, h.stepUp(t, wrongCode), "code %d", i+11)
	}
	wantLockedFor(t, h, h.stepUp(t, wrongCode), 30*time.Minute, "the twentieth")
}

// Owner ruling 2026-11-21: identity.users.create is held and conferred only at
// the Administrator tier or above, so it cannot be requested below that tier
// and a pending request for it cannot be approved for such a member.

func TestRequestPermissionElevation_UsersCreateIsAskedOnlyAtTheAdministratorTier(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, tc := range []struct {
		name string
		rank authority.Rank
		perm string
		want error
	}{
		{"a manager asks for it", authority.RankManager, p.Users.Create, authority.ErrAdminTierOnly},
		{"a team lead asks for it", authority.RankTeamLead, p.Users.Create, authority.ErrAdminTierOnly},
		{"an executive asks for it", authority.RankUser, p.Users.Create, authority.ErrAdminTierOnly},
		{"a member with no role asks for it", authority.RankNone, p.Users.Create, authority.ErrAdminTierOnly},
		{"a manager asks for another name", authority.RankManager, p.Users.Update, nil},
		{"an administrator asks for it", authority.RankAdmin, p.Users.Create, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reqs, mems := newFakePermissionRequestRepo(), newFakeMembershipRepoForPermReq()
			requester := freshMembershipForPermReq(t)
			_ = mems.Add(t.Context(), requester) // arch-test:ignore-err - test fixture setup
			h := command.NewRequestPermissionElevationHandler(reqs, mems, fixedTimeFn(), func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) })
			_, err := h.Handle(t.Context(), command.RequestPermissionElevationCommand{
				Actor:                 actorAs(t, requester.ID(), tc.rank, p.Meta.RequestPermissionElevation),
				TenantID:              requester.TenantID(),
				RequesterMembershipID: requester.ID(),
				Permission:            permission.FromConstant(tc.perm),
				Reason:                "need to onboard 5 users for monthly sales drive",
			})
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("Handle: %v, want %v", err, tc.want)
			}
		})
	}
}

// A stale pending request for it (stored before the ruling) is never approved
// for a requester below the tier: not by an Administrator, not by an owner, and
// it stays pending (it can still be denied or cancelled).
func TestApprove_UsersCreateIsNotApprovedBelowTheAdministratorTier(t *testing.T) {
	t.Parallel()
	create := permission.IdentityPermissions.Users.Create
	for who, mk := range map[string]func(w *prWorld, c prCast) authority.Actor{
		"an administrator": func(_ *prWorld, c prCast) authority.Actor {
			return actorAs(t, c.admin.ID(), authority.RankAdmin, tenantAdminEffective()...)
		},
		"an owner": func(w *prWorld, _ prCast) authority.Actor {
			return actorAs(t, w.member(t, w.owner).ID(), authority.RankOwner, tenantAdminEffective()...)
		},
	} {
		t.Run(who, func(t *testing.T) {
			t.Parallel()
			w := newPRWorld(t)
			c := w.cast(t)
			for name, requester := range map[string]*prRequester{"an executive": {c.exec}, "a manager": {c.mgr}, "a team lead": {c.tl}} {
				req := w.pending(t, requester.m, create, 0)
				err := w.approveAs(mk(w, c), req)
				if !errors.Is(err, authority.ErrAdminTierOnly) {
					t.Errorf("approving it for %s: %v, want ErrAdminTierOnly", name, err)
				}
				if _, held := grantOf(requester.m, create); held {
					t.Errorf("%s was granted it", name)
				}
				if got, _ := w.reqs.GetByID(t.Context(), awTenant, req.ID()); got.State() != permissionrequest.StatePending {
					t.Errorf("the request for %s is %s, want it left pending", name, got.State())
				}
			}
		})
	}
}

type prRequester struct{ m *membership.Membership }
