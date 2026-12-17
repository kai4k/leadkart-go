package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// Round 5: the order of one code attempt (the challenge is current, the code is counted, then it is tried) and
// what a right code may undo, each seen from inside the moment the code is tried.

// triedFactors runs onTry each time a code is about to be tried: under the factor's row lock, in the
// transaction of what a right code opens.
type triedFactors struct {
	mfa.Repository
	onTry *func(ctx context.Context)
}

func (f triedFactors) UpdateByID(ctx context.Context, id string, fn func(*mfa.Factor) (bool, error)) error {
	if *f.onTry != nil {
		(*f.onTry)(ctx)
	}
	return f.Repository.UpdateByID(ctx, id, fn)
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
		return true, l.RotateSecurityStamp("password_changed", *h.clock)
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
	h, onTry := newTriedHolder(t)
	h.wrongStepUps(t, 9)
	h.wait(16 * time.Minute)
	token := h.passwordStep(t, h.s.PersonID).Challenge.Token
	ctx, hangUp := context.WithCancel(t.Context())
	*onTry = func(context.Context) {
		h.changeLogin(t)
		hangUp()
	}
	_, err := h.handler.NewMfaLogin().Handle(ctx, command.MfaLoginCommand{Token: token, Code: h.rightCode(t)})
	if !errors.Is(err, command.ErrMfaChallengeExpired) {
		t.Fatalf("a challenge outdated meanwhile: %v, want it expired", err)
	}
	if got := lockoutNotices(h.mfaRig); len(got) != 1 {
		t.Fatalf("notices %+v, want the standing lock's", got)
	}
	*onTry = nil
	wantLockedFor(t, h, h.stepUp(t, wrongCode), 15*time.Minute, "the next code")
}
