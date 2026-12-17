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
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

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
			if _, err := h.logins.UpdateByIDsOnFailedLogins(t.Context(), []membership.ID{h.s.LoginID}, login.StandardLockoutPolicy(), *h.clock); err != nil {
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
		return true, l.ResetPasswordByAdmin(l.PasswordHash(), "admin", h.clock.Add(24*time.Hour), *h.clock)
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
	s, claims, secret := signedInAt(t, rig, tenant.PlatformSlug)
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

// A right code that opens nothing (its challenge went stale) is not accepted: the lock its registration set
// stands, and is told.
func TestMfaCodes_ARightCodeThatOpensNothingLeavesItsLockAndIsTold(t *testing.T) {
	t.Parallel()
	h := newHolder(t)
	h.wrongStepUps(t, 9)
	h.wait(16 * time.Minute)
	ch := h.passwordStep(t, h.s.PersonID)
	l, err := h.logins.GetByID(t.Context(), h.s.LoginID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.logins.UpdateByID(t.Context(), l.Owner(), func(l *login.Login) (bool, error) {
		return true, l.RotateSecurityStamp("password_changed", *h.clock)
	}); err != nil {
		t.Fatal(err)
	}
	_, err = h.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: ch.Challenge.Token, Code: h.rightCode(t)})
	if !errors.Is(err, command.ErrMfaChallengeExpired) {
		t.Fatalf("a stale challenge: %v, want it expired", err)
	}
	if got := lockoutNotices(h.mfaRig); len(got) != 1 {
		t.Fatalf("notices %+v, want the standing lock's", got)
	}
	wantLockedFor(t, h, h.stepUp(t, wrongCode), 15*time.Minute, "the next code")
}

// countedFactors counts the codes checked for real: each is one update of the factor under its row lock.
type countedFactors struct {
	mfa.Repository
	checked *int
}

func (c countedFactors) UpdateByID(ctx context.Context, id string, fn func(*mfa.Factor) (bool, error)) error {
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
