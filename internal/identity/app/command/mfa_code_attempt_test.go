package command_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"strings"
	"testing"
	"time"
)

// Round 5: the order of one code attempt (the challenge is current, the code is counted, then it is tried) and
// what a right code may undo, each seen from inside the moment the code is tried.

// triedFactors runs onTry each time a code is about to be tried: under the factor's row lock, in the
// transaction of what a right code opens.
type triedFactors struct {
	mfa.Repository
	onTry *func(ctx context.Context)
}

func (f triedFactors) UpdateByID(ctx context.Context, id mfa.ID, fn func(*mfa.Factor) (bool, error)) error {
	if *f.onTry != nil {
		(*f.onTry)(ctx)
	}
	return f.Repository.UpdateByID(ctx, mfa.ID(id), fn)
}

// newTriedHolder is newHolder with a hook on each try of a code, off until the test sets it.
func newTriedHolder(t *testing.T) (holder, *func(ctx context.Context)) {
	t.Helper()
	onTry := new(func(ctx context.Context))
	events := &sentEvents{}
	rig := newMfaRigWith(t, false, &mfaBudget{allow: 1000}, whileRequested{events}, events, command.MfaSettings{},
		func(r mfa.Repository) mfa.Repository { return triedFactors{Repository: r, onTry: onTry} })
	return holderOf(t, rig), onTry
}

// whileRequested is an outbox that, like Postgres, writes nothing once its context is cancelled.
type whileRequested struct{ *sentEvents }

func (w whileRequested) EnqueueInTx(ctx context.Context, ev ...integrationevents.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return w.sentEvents.EnqueueInTx(ctx, ev...)
}

func (h holder) codeCount(t *testing.T) mfa.CodeCount {
	t.Helper()
	c, err := h.codes.Get(t.Context(), h.s.PersonID.String())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// changeLogin rotates the stamp of the holder's login, as a changed password does.
func (h holder) changeLogin(t *testing.T) {
	t.Helper()
	l, err := h.logins.GetByID(t.Context(), h.s.LoginID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.logins.UpdateByID(t.Context(), l.Owner(), func(l *login.Login) (bool, error) {
		return true, l.RotateSecurityStamp("password_changed", person.NewSecurityStamp(ids.NewV7()), *h.clock)
	}); err != nil {
		t.Fatal(err)
	}
}

func (h holder) giveCode(t *testing.T, token, code string) error {
	t.Helper()
	_, err := h.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: token, Code: code})
	return err
}

// F3: a code is counted before it is tried, at sign-in and stepping up, so codes given at once can never all be
// tried before the lock their count sets.
func TestMfaCodes_ACodeIsCountedBeforeItIsTried(t *testing.T) {
	t.Parallel()
	h, onTry := newTriedHolder(t)
	var tries []int
	*onTry = func(context.Context) { tries = append(tries, h.codeCount(t).Failed) }
	for i, give := range []func(*testing.T, string) error{h.stepUp, h.signIn, h.stepUp, h.signIn} {
		wantWrongCode(t, give(t, wrongCode), "code %d", i+1)
		if len(tries) != i+1 || tries[i] != i+1 {
			t.Fatalf("code %d was tried with the counts %v stored, want itself counted first", i+1, tries)
		}
	}
}

// F4: a right step-up ends the count, as a right sign-in does.
func TestMfaCodes_ARightCodeOnEitherRouteEndsTheCount(t *testing.T) {
	t.Parallel()
	for name, give := range map[string]func(holder, *testing.T, string) error{"step-up": holder.stepUp, "sign-in": holder.signIn} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHolder(t)
			for i := range 3 {
				wantWrongCode(t, h.stepUp(t, wrongCode), "code %d", i+1)
			}
			h.wait(time.Minute)
			if err := give(h, t, h.rightCode(t)); err != nil {
				t.Fatalf("the right code: %v", err)
			}
			if got := h.codeCount(t); got != (mfa.CodeCount{}) {
				t.Fatalf("after the right code: %+v, want no count", got)
			}
		})
	}
}

// F4: a right code never lifts the lock another attempt set while it was being tried: it is refused with that
// lock and opens nothing.
func TestMfaCodes_ARightCodeNeverLiftsALockAnotherAttemptSet(t *testing.T) {
	t.Parallel()
	for name, give := range map[string]func(holder, *testing.T, string) error{"step-up": holder.stepUp, "sign-in": holder.signIn} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, onTry := newTriedHolder(t)
			h.wait(time.Minute)
			before, err := h.families.CountForPerson(t.Context(), h.s.PersonID)
			if err != nil {
				t.Fatal(err)
			}
			*onTry = func(ctx context.Context) {
				for { // the codes of other attempts, up to the one that locks
					a, err := h.codes.Register(ctx, h.s.PersonID.String(), mfa.StandardCodeLockPolicy(), *h.clock)
					if err != nil || a.LocksCodes() {
						return
					}
				}
			}
			wantLockedFor(t, h, give(h, t, h.rightCode(t)), 15*time.Minute, "a right code over another attempt's lock")
			if now, err := h.families.CountForPerson(t.Context(), h.s.PersonID); err != nil || now != before {
				t.Fatalf("%d sessions (%v), want still %d", now, err, before)
			}
			fam, err := h.families.GetByID(t.Context(), refreshtoken.FamilyID(h.claims.FamilyID))
			if err != nil || !fam.StepUpAt().IsZero() {
				t.Fatalf("stepped up at %v (%v), want never", fam.StepUpAt(), err)
			}
		})
	}
}

// F5: a challenge is refused before anything is counted once it is out of date: the person signed in since, or
// their login changed (a new password, a factor reset by staff). Its codes, right or wrong, are never tried.
func TestMfaCodes_AnOutdatedChallengeCountsAndTriesNothing(t *testing.T) {
	t.Parallel()
	for name, outdate := range map[string]func(*testing.T, holder){
		"the login changed": func(t *testing.T, h holder) { t.Helper(); h.changeLogin(t) },
		"the person signed in": func(t *testing.T, h holder) {
			t.Helper()
			if err := h.signIn(t, h.rightCode(t)); err != nil {
				t.Fatal(err)
			}
			h.wait(mfa.Period) // the next code is a new one
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, onTry := newTriedHolder(t)
			h.wait(time.Minute)
			old := h.passwordStep(t, h.s.PersonID).Challenge.Token
			outdate(t, h)
			counted := h.codeCount(t)
			l, err := h.logins.GetByID(t.Context(), h.s.LoginID)
			if err != nil {
				t.Fatal(err)
			}
			failed := l.FailedLoginCount()
			*onTry = func(context.Context) { t.Error("a code of an outdated challenge was tried") }
			for i, code := range []string{wrongCode, "aaaaa-aaaaa", h.rightCode(t)} {
				if err := h.giveCode(t, old, code); !errors.Is(err, command.ErrMfaChallengeExpired) {
					t.Fatalf("code %d of an outdated challenge: %v, want it expired", i+1, err)
				}
			}
			if got := h.codeCount(t); got != counted {
				t.Fatalf("counted %+v, want still %+v", got, counted)
			}
			if l, err = h.logins.GetByID(t.Context(), h.s.LoginID); err != nil || l.FailedLoginCount() != failed {
				t.Fatalf("%d failures on the login (%v), want still %d", l.FailedLoginCount(), err, failed)
			}
			if got := lockoutNotices(h.mfaRig); len(got) != 0 {
				t.Fatalf("notices %+v, want none", got)
			}
		})
	}
}

// A right code that opens nothing (its login changed while the code was being tried, after the challenge was
// found current) is not accepted: the lock its registration set stands, and is told even when the caller has
// hung up meanwhile (F4).
func TestMfaCodes_ARightCodeThatOpensNothingLeavesItsLockAndIsTold(t *testing.T) {
	t.Parallel()
	for name, hangsUp := range map[string]bool{"the caller waits": false, "the caller hangs up": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, onTry := newTriedHolder(t)
			h.wrongStepUps(t, 9)
			h.wait(16 * time.Minute)
			token := h.passwordStep(t, h.s.PersonID).Challenge.Token
			ctx, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			*onTry = func(context.Context) {
				h.changeLogin(t)
				if hangsUp {
					hangUp()
				}
			}
			_, err := h.handler.NewMfaLogin().Handle(ctx, command.MfaLoginCommand{Token: token, Code: h.rightCode(t)})
			if err == nil || !hangsUp && !errors.Is(err, command.ErrMfaChallengeExpired) {
				t.Fatalf("a challenge outdated meanwhile: %v, want it expired", err)
			}
			if got := lockoutNotices(h.mfaRig); len(got) != 1 {
				t.Fatalf("notices %+v, want the standing lock's", got)
			}
			*onTry = nil
			wantLockedFor(t, h, h.stepUp(t, wrongCode), 15*time.Minute, "the next code")
		})
	}
}

// wrongCodeNotices is every notice of wrong codes below the lock, in order.
func wrongCodeNotices(rig mfaRig) []integrationevents.MfaWrongCodesV1 {
	var out []integrationevents.MfaWrongCodesV1
	for _, e := range rig.events.got {
		if w, ok := e.(integrationevents.MfaWrongCodesV1); ok {
			out = append(out, w)
		}
	}
	return out
}

// wrongCodesStored counts n wrong codes as the routes count them, waiting each lock out.
func (h holder) wrongCodesStored(t *testing.T, n int) {
	t.Helper()
	for range n {
		a, err := h.codes.Register(t.Context(), h.s.PersonID.String(), mfa.StandardCodeLockPolicy(), *h.clock)
		if err != nil || !a.Counted {
			t.Fatalf("register: %+v, %v", a, err)
		}
		if a.LocksCodes() {
			*h.clock = a.LockedUntil
		}
	}
}

// F1b: a right code that ends five or more wrong ones tells the person, with how many; fewer are a person
// mistyping and tell nobody. The codes a lock told are not told again: only those after it count.
func TestMfaCodes_ARightCodeTellsOfTheWrongOnesBeforeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		wrong, told int
		afterLock   bool
	}{{0, 0, false}, {4, 0, false}, {5, 5, false}, {9, 9, false}, {10, 0, false}, {14, 0, false}, {15, 5, true}, {19, 9, true}, {20, 0, false}, {25, 5, true}} {
		h := newHolder(t)
		h.wait(time.Minute)
		h.wrongCodesStored(t, tc.wrong)
		if err := h.signIn(t, h.rightCode(t)); err != nil {
			t.Fatalf("%d wrong codes, then the right one: %v", tc.wrong, err)
		}
		got := wrongCodeNotices(h.mfaRig)
		if tc.told == 0 {
			if len(got) != 0 {
				t.Errorf("%d wrong codes: told %+v, want nothing", tc.wrong, got)
			}
			continue
		}
		if len(got) != 1 || got[0].WrongCodes != tc.told || got[0].AfterLock != tc.afterLock || got[0].PersonID.String() != h.s.PersonID.String() ||
			got[0].NotifyMembershipID != h.s.LoginID.String() || got[0].NotifyTenantID == "" || !got[0].OccurredAtUTC.Equal(*h.clock) {
			t.Errorf("%d wrong codes: told %+v, want one notice of %d (after a lock: %v)", tc.wrong, got, tc.told, tc.afterLock)
		}
		h.wait(mfa.Period)
		if err := h.signIn(t, h.rightCode(t)); err != nil {
			t.Fatal(err)
		}
		if again := wrongCodeNotices(h.mfaRig); len(again) != 1 {
			t.Errorf("%d wrong codes: told again by the next sign-in: %+v", tc.wrong, again)
		}
	}
}

// F1b: a step-up tells as a sign-in does; a right code that opens nothing does not (the count stands); and a
// notice that cannot be written opens nothing: the count never ends in silence.
func TestMfaCodes_TheWrongCodesNoticeIsWrittenWithWhatTheCodeOpens(t *testing.T) {
	t.Parallel()
	t.Run("a step-up", func(t *testing.T) {
		t.Parallel()
		h := newHolder(t)
		h.wait(time.Minute)
		h.wrongCodesStored(t, 5)
		if err := h.stepUp(t, h.rightCode(t)); err != nil {
			t.Fatal(err)
		}
		if got := wrongCodeNotices(h.mfaRig); len(got) != 1 || got[0].WrongCodes != 5 {
			t.Fatalf("told %+v, want the five", got)
		}
	})
	t.Run("an outbox that is down", func(t *testing.T) {
		t.Parallel()
		events := &sentEvents{}
		h := holderOf(t, newMfaRigWith(t, false, &mfaBudget{allow: 100}, failingWrongCodes{events}, events, command.MfaSettings{}, nil))
		h.wait(time.Minute)
		h.wrongCodesStored(t, 5)
		if err := h.signIn(t, h.rightCode(t)); err == nil || errors.Is(err, command.ErrMfaChallengeExpired) {
			t.Fatalf("a sign-in whose notice was not written: %v, want the failure", err)
		}
		if got := h.codeCount(t); got.Failed != 6 {
			t.Fatalf("the count after it: %+v, want still six", got)
		}
	})
}

// failingWrongCodes is the outbox that refuses the wrong-codes notice (and only it).
type failingWrongCodes struct{ *sentEvents }

func (f failingWrongCodes) EnqueueInTx(ctx context.Context, ev ...integrationevents.Event) error {
	for _, e := range ev {
		if _, ok := e.(integrationevents.MfaWrongCodesV1); ok {
			return errors.New("outbox down")
		}
	}
	return f.sentEvents.EnqueueInTx(ctx, ev...)
}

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

// The known browser (ADR 0079 amendment): a device token of any kind (none, valid, another email's, tampered,
// malformed, expired) changes neither the number of password verifies nor the number of counter statements
// of an attempt, so no case is told from another by its work; and an address with no account answers the same
// whatever token it carries (the phantom counter, no browser row).
func TestLogin_EveryKindOfDeviceTokenCostsTheSameWork(t *testing.T) {
	t.Parallel()
	for _, right := range []bool{false, true} {
		r := newKnownRig(t)
		valid := r.firstDeviceToken(t)
		parts := strings.Split(valid.Reveal(), ".")
		tampered := command.DeviceToken(strings.Join([]string{parts[0], parts[1], parts[2], "AAAA" + parts[3][4:]}, "."))
		expired := command.DeviceToken(r.issuer.IssueDeviceToken(r.p.Email(), mustDeviceID(t)))
		r.advance(jwt.DeviceTokenTTL + time.Hour)
		kinds := map[string]command.DeviceToken{
			"none": "", "valid": command.DeviceToken(r.issuer.IssueDeviceToken(r.p.Email(), mustDeviceID(t))),
			"another email's": command.DeviceToken(r.issuer.IssueDeviceToken(otherAddress(t), mustDeviceID(t))),
			"tampered":        tampered, "malformed": "v1.x.y.z", "expired": expired,
		}
		password := "WRONG-password"
		if right {
			password = knownPassword
		}
		type work struct{ verifies, statements int }
		got := map[string]work{}
		for name, token := range kinds {
			spy := &verifySpy{}
			h := r.handler.WithPasswordVerifier(spy.verify)
			before := r.logins.CounterCalls() + r.devices.Calls()
			_, _ = h.Handle(t.Context(), command.LoginCommand{Email: r.p.Email(), Password: password, DeviceToken: token})
			got[name] = work{len(spy.snapshot()), r.logins.CounterCalls() + r.devices.Calls() - before}
			// A right password opens a challenge here; the second step is a request of its own.
		}
		for name, w := range got {
			if w != got["none"] {
				t.Errorf("right=%v: %s costs %+v, want what no token costs, %+v", right, name, w, got["none"])
			}
		}
		if got["none"].verifies != 1 {
			t.Errorf("right=%v: %d verifies, want 1", right, got["none"].verifies)
		}
	}
}
