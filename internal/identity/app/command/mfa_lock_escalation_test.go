package command_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// Round 3, I-A: the lock escalation of a person who holds a live factor applies to EVERY lock, whichever
// step trips it, and the "password right, second factor wrong" notice fires once per lock whenever the
// window held a correct password (a fact kept on the person's budget row, never in process).

func lockoutNotices(rig mfaRig) []integrationevents.MfaCodeLockoutV1 {
	var out []integrationevents.MfaCodeLockoutV1
	for _, e := range rig.events.got {
		if l, ok := e.(integrationevents.MfaCodeLockoutV1); ok {
			out = append(out, l)
		}
	}
	return out
}

func (rig mfaRig) wrongCodes(t *testing.T, who person.ID, n int) {
	t.Helper()
	ch := rig.passwordStep(t, who)
	for range n {
		_, err := rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: ch.Challenge.Token, Code: "000000"})
		var bad *command.MfaCodeInvalidError
		if !errors.As(err, &bad) && !errors.Is(err, command.ErrAccountLocked) {
			t.Fatalf("a wrong code: %v, want mfa_code_invalid or the lock", err)
		}
	}
}

func (rig mfaRig) afterLock(until time.Time) {
	*rig.clock = until.Add(login.StandardLockoutPolicy().Window + time.Minute)
}

// codeLock trips the first lock the way a code guesser does: password, 5 codes, password, 3 codes.
func (rig mfaRig) codeLock(t *testing.T, who person.ID) time.Time {
	t.Helper()
	rig.wrongCodes(t, who, command.MfaChallengeAttempts)
	rig.wrongCodes(t, who, 3)
	got := lockoutNotices(rig)
	if len(got) == 0 {
		t.Fatal("the code lock was not told")
	}
	return got[len(got)-1].LockedUntil
}

func TestMfaLogin_ALockTrippedAtThePasswordStepEscalatesAndIsToldOnce(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, false)
	s, _, _ := signedInWithFactor(t, rig)
	p, err := rig.persons.GetByID(t.Context(), s.PersonID)
	if err != nil {
		t.Fatal(err)
	}
	until := rig.codeLock(t, s.PersonID) // the first lock: 15 minutes
	rig.afterLock(until)

	// the review's sequence: login (1), 5 codes, login (7), 2 codes, login (10) trips the lock at the password step
	start := *rig.clock
	rig.wrongCodes(t, s.PersonID, command.MfaChallengeAttempts)
	rig.wrongCodes(t, s.PersonID, 2)
	_, err = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: staffPassword, DeviceLabel: "unit"})
	if !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("the tenth attempt: %v, want the lock", err)
	}
	if got := command.LockedUntilFromError(err); !got.Equal(start.Add(30 * time.Minute)) {
		t.Fatalf("the lock tripped at the password step lasts until %v, want %v (the 2nd lock in a row: 30 minutes)", got, start.Add(30*time.Minute))
	}
	got := lockoutNotices(rig)
	if len(got) != 2 || got[1].Streak != 2 || !got[1].LockedUntil.Equal(start.Add(30*time.Minute)) {
		t.Fatalf("notices %+v, want exactly one more, for the 30 minute lock (streak 2)", got)
	}
}

func TestMfaLogin_AWrongPasswordLockOfAFactorHolderEscalatesWithoutTheNotice(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, false)
	s, _, _ := signedInWithFactor(t, rig)
	p, err := rig.persons.GetByID(t.Context(), s.PersonID)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour} {
		start := *rig.clock
		var last error
		for range person.MaxFailedLogins {
			_, last = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "not the password", DeviceLabel: "unit"})
		}
		if !errors.Is(last, command.ErrAccountLocked) {
			t.Fatalf("lock %d: %v, want the lock", i+1, last)
		}
		if got := command.LockedUntilFromError(last); !got.Equal(start.Add(want)) {
			t.Fatalf("lock %d (wrong passwords only) until %v, want +%v", i+1, got, want)
		}
		rig.afterLock(start.Add(want))
	}
	if got := lockoutNotices(rig); len(got) != 0 {
		t.Fatalf("notices %+v, want none: no correct password was given in those windows", got)
	}
}

func TestMfaLogin_AFullSignInEndsTheStreakWhateverStepTrippedIt(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, false)
	s, _, secret := signedInWithFactor(t, rig)
	p, err := rig.persons.GetByID(t.Context(), s.PersonID)
	if err != nil {
		t.Fatal(err)
	}
	wrongPasswordLock := func() time.Time {
		var last error
		for range person.MaxFailedLogins {
			_, last = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "not the password", DeviceLabel: "unit"})
		}
		if !errors.Is(last, command.ErrAccountLocked) {
			t.Fatalf("want the lock: %v", last)
		}
		return command.LockedUntilFromError(last)
	}
	until := wrongPasswordLock()
	rig.afterLock(until)
	ch := rig.passwordStep(t, s.PersonID)
	if _, err := rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: ch.Challenge.Token, Code: codeAt(t, secret, *rig.clock)}); err != nil {
		t.Fatalf("the full sign-in: %v", err)
	}
	start := *rig.clock
	var last error
	for range person.MaxFailedLogins {
		_, last = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "not the password", DeviceLabel: "unit"})
	}
	if got := command.LockedUntilFromError(last); !got.Equal(start.Add(15 * time.Minute)) {
		t.Fatalf("the lock after a full sign-in until %v, want +15 minutes (the streak was reset)", got)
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

// Round 3, M-D: a lock notice that cannot be written never replaces the answer (the lock) and never skips the
// lock's own announcement; the failure is logged with the request id.
func TestMfaLogin_AFailedLockNoticeNeitherReplacesTheAnswerNorSkipsTheAnnouncement(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	events := &sentEvents{}
	rig := newMfaRigWith(t, false, &mfaBudget{allow: 100}, failingLockNotices{events}, events, command.MfaSettings{
		Log:       slog.New(slog.NewTextHandler(&logs, nil)),
		RequestID: func(context.Context) string { return "req-1234" },
	}, nil)
	s, _, _ := signedInWithFactor(t, rig)
	var last error
	for range 2 {
		ch := rig.passwordStep(t, s.PersonID)
		for range command.MfaChallengeAttempts {
			_, last = rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: ch.Challenge.Token, Code: "000000"})
			if errors.Is(last, command.ErrAccountLocked) {
				break
			}
		}
	}
	if !errors.Is(last, command.ErrAccountLocked) {
		t.Fatalf("the answer of the locking attempt: %v, want the lock", last)
	}
	if n := lockEventsOf(rig.logins.Events, s.LoginID); n != 1 {
		t.Fatalf("%d lock announcements, want the one the lock is owed", n)
	}
	if got := logs.String(); !strings.Contains(got, "req-1234") || !strings.Contains(got, "outbox down") {
		t.Fatalf("log %q, want the failure with the request id", got)
	}
}
