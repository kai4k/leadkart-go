package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// Final review fix wave (production lane B): replacement keeps the held factor until the new one is
// confirmed (sec2 I-1), self enrolment is staff only and needs a step-up proven with the held factor
// on both legs (sec2 I-2), and a correct password followed by wrong codes is told to the person, the
// lock doubling per lock in a row (sec2 I-3).

const staffPassword = "correct horse battery staple"

// staffWithFactor is a platform member signed in with their confirmed factor at testNow (required
// mode), answering the session, the factor's secret and the person.
func staffWithFactor(t *testing.T) (mfaRig, command.SignedInSession, string) {
	t.Helper()
	rig := newMfaRig(t, true)
	s, _, secret := signedInAt(t, rig, tenant.PlatformSlug)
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
	seedFamilyIn(t, rig.families, s.PersonID, tenant.ID(ids.NewV7().String()))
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

// sec2 I-3: a correct password followed by wrong codes trips a lock that is told to the person once
// (a security notice), and each lock in a row doubles; a successful sign-in ends the streak.
func TestMfaLogin_ASecondFactorLockIsToldOnceAndDoubles(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, false)
	s, _, secret := signedInWithFactor(t, rig)
	lockouts := func() []integrationevents.MfaCodeLockoutV1 {
		var out []integrationevents.MfaCodeLockoutV1
		for _, e := range rig.events.got {
			if l, ok := e.(integrationevents.MfaCodeLockoutV1); ok {
				out = append(out, l)
			}
		}
		return out
	}
	guessUntilLocked := func() error {
		var last error
		for range 2 { // two challenges: 1 + 5, then 1 + 3 attempts reach the 10-try lock
			ch := rig.passwordStep(t, s.PersonID)
			for range command.MfaChallengeAttempts {
				_, last = rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: ch.Challenge.Token, Code: "000000"})
				if errors.Is(last, command.ErrAccountLocked) {
					return last
				}
			}
		}
		return last
	}
	for i, want := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour} {
		start := *rig.clock
		if err := guessUntilLocked(); !errors.Is(err, command.ErrAccountLocked) {
			t.Fatalf("lock %d: %v, want the lock", i+1, err)
		}
		got := lockouts()
		if len(got) != i+1 {
			t.Fatalf("lock %d: %d notices, want one per lock", i+1, len(got))
		}
		if until := got[i].LockedUntil; !until.Equal(start.Add(want)) || got[i].NotifyMembershipID != s.LoginID.String() {
			t.Fatalf("lock %d: notice %+v, want locked until +%v told to the login", i+1, got[i], want)
		}
		*rig.clock = start.Add(want + login.StandardLockoutPolicy().Window + time.Minute)
	}
	ch := rig.passwordStep(t, s.PersonID)
	if _, err := rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: ch.Challenge.Token, Code: codeAt(t, secret, *rig.clock)}); err != nil {
		t.Fatalf("the right code after the locks: %v", err)
	}
	if f, _ := rig.factors.GetLive(t.Context(), s.PersonID.String()); f.CodeLockStreak() != 0 {
		t.Fatalf("streak %d after a successful sign-in, want 0", f.CodeLockStreak())
	}
	start := *rig.clock
	if err := guessUntilLocked(); !errors.Is(err, command.ErrAccountLocked) {
		t.Fatal(err)
	}
	if got := lockouts(); !got[len(got)-1].LockedUntil.Equal(start.Add(15 * time.Minute)) {
		t.Fatalf("the lock after a reset streak: %+v, want 15 minutes again", got[len(got)-1])
	}

}

// sec2 M-7: the enrolment start rechecks the challenge: a password changed since it was issued spends it.
func TestMfaEnrolment_StartRechecksTheChallenge(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, true)
	p := newUUIDPerson(t)
	tn := newTenantWithSlug(t, "platform")
	rig.router.slugs = map[tenant.ID]string{tn.ID(): tenant.PlatformSlug}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig.wiredLoginRig, p, m, staffPassword)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	ch := rig.passwordStep(t, p.ID())
	if err := rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.RotateSecurityStamp("password_changed", testNow)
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
