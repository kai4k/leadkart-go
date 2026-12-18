package command_test

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// Staff two-step sign-in (production lane Task 14): the command layer over per-aggregate fakes.
// The wire, the lockout counts and the modes are proven end to end in cmd/api
// (mfa_login_e2e_test.go).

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
func newMfaRigWith(t *testing.T, required bool, attempts command.MfaAttemptSpender, enqueuer command.MfaEventEnqueuer, events *sentEvents, base command.MfaSettings, wrap func(mfa.Repository) mfa.Repository) mfaRig {
	t.Helper()
	codes := mfatest.NewFakeCodeCounts()
	strikes := newFakeStrikes()
	rig := newLoginRigOver(t, codeCountUoW{codes})
	factors := mfatest.NewFakeRepository()
	var held mfa.Repository = factors
	if wrap != nil {
		held = wrap(factors)
	}
	rig.handler = rig.handler.WithMfa(command.MfaSettings{
		Log: logOr(base.Log), RequestID: base.RequestID,
		Factors: held, Box: testBox, Required: required, Events: enqueuer,
		Attempts: attempts, Codes: codes, Strikes: strikes,
		NewFactorID: func() string { return ids.NewV7().String() }, Rand: rand.Reader,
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
	f, err := mfa.NewFactor(ids.NewV7().String(), personID, "", secret, testBox, past)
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
	rig.router.slugs = map[tenant.ID]string{tn.ID(): tenant.PlatformSlug}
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
