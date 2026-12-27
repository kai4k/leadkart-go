package login_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// Lockout-policy tests per ADR 0053, per login since the ADR 0079 amendment (fix round 1, C1).
// Pure aggregate-level coverage; repository / login-flow tests live elsewhere.

// ----- RegisterFailedLogin --------------------------------------------------

func TestLogin_RegisterFailedLogin_BelowThreshold_OnlyIncrements(t *testing.T) {
	t.Parallel()
	p := fresh(t)
	_ = p.PullEvents()

	now := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	for i := 1; i < person.MaxFailedLogins; i++ {
		p.RegisterFailedLogin(now.Add(time.Duration(i) * time.Second))
		if got := p.FailedLoginCount(); got != i {
			t.Errorf("after attempt %d: FailedLoginCount = %d, want %d", i, got, i)
		}
		if p.IsLocked(now.Add(time.Hour)) {
			t.Errorf("attempt %d: account should NOT be locked yet", i)
		}
	}
	if evs := p.PullEvents(); len(evs) != 0 {
		t.Errorf("expected 0 lock events below threshold, got %d", len(evs))
	}
}

func TestLogin_RegisterFailedLogin_AtThreshold_Locks(t *testing.T) {
	t.Parallel()
	p := fresh(t)
	_ = p.PullEvents()

	base := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	var lastNow time.Time
	for i := 0; i < person.MaxFailedLogins; i++ {
		lastNow = base.Add(time.Duration(i) * time.Second)
		p.RegisterFailedLogin(lastNow)
	}
	if !p.IsLocked(lastNow.Add(time.Second)) {
		t.Fatalf("account should be locked at threshold")
	}
	wantUntil := lastNow.Add(person.LockoutDuration)
	if got := p.LockedUntil(); !got.Equal(wantUntil) {
		t.Errorf("LockedUntil = %v, want %v", got, wantUntil)
	}

	events := p.PullEvents()
	var locked *login.AccountLockedEvent
	for i := range events {
		if le, ok := events[i].(login.AccountLockedEvent); ok {
			locked = &le
			break
		}
	}
	if locked == nil {
		t.Fatal("expected PersonAccountLockedEvent")
	}
	if locked.FailedCount != person.MaxFailedLogins {
		t.Errorf("locked.FailedCount = %d, want %d", locked.FailedCount, person.MaxFailedLogins)
	}
	if !locked.LockedUntil.Equal(wantUntil) {
		t.Errorf("locked.LockedUntil = %v, want %v", locked.LockedUntil, wantUntil)
	}
}

func TestLogin_RegisterFailedLogin_OutsideWindow_ResetsCounter(t *testing.T) {
	t.Parallel()
	p := fresh(t)
	_ = p.PullEvents()

	t0 := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	// Build up some failures inside the first window.
	for i := range 3 {
		p.RegisterFailedLogin(t0.Add(time.Duration(i) * time.Second))
	}
	if got := p.FailedLoginCount(); got != 3 {
		t.Fatalf("setup: FailedLoginCount = %d, want 3", got)
	}

	// Next attempt arrives well outside the sliding window — counter
	// MUST reset to 1, NOT increment to 4.
	outside := t0.Add(person.LockoutWindow + time.Minute)
	p.RegisterFailedLogin(outside)
	if got := p.FailedLoginCount(); got != 1 {
		t.Errorf("after outside-window attempt: FailedLoginCount = %d, want 1", got)
	}
	if p.IsLocked(outside.Add(time.Second)) {
		t.Errorf("account should NOT be locked after window-reset attempt")
	}
}

// TestLogin_RegisterFailedLogin_RelocksAfterExpiry guards the re-lock
// bug: lockedUntil is cleared only on successful login, so after a first
// lockout EXPIRES (the user never logs in to clear it) a fresh run of
// failures in a new window must still re-lock. The prior gate
// (lockedUntil.IsZero()) left it permanently non-zero-but-past, silently
// suppressing every subsequent lockout — a brute-force bypass.
func TestLogin_RegisterFailedLogin_RelocksAfterExpiry(t *testing.T) {
	t.Parallel()
	p := fresh(t)
	_ = p.PullEvents()

	base := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	// First lockout.
	for i := 0; i < person.MaxFailedLogins; i++ {
		p.RegisterFailedLogin(base.Add(time.Duration(i) * time.Second))
	}
	firstUntil := p.LockedUntil()
	if firstUntil.IsZero() {
		t.Fatal("setup: first lockout should set LockedUntil")
	}
	_ = p.PullEvents()

	// Jump past the lockout AND the sliding window so the next failure
	// starts a fresh count; the expired lock must not block re-locking.
	after := firstUntil.Add(person.LockoutWindow + time.Minute)
	if p.IsLocked(after) {
		t.Fatal("setup: lockout should have expired by `after`")
	}
	for i := 0; i < person.MaxFailedLogins; i++ {
		p.RegisterFailedLogin(after.Add(time.Duration(i) * time.Second))
	}

	lastNow := after.Add(time.Duration(person.MaxFailedLogins-1) * time.Second)
	if !p.IsLocked(lastNow.Add(time.Second)) {
		t.Fatal("account must RE-LOCK after a fresh run of failures post-expiry")
	}
	if got := p.LockedUntil(); !got.After(firstUntil) {
		t.Errorf("re-lock LockedUntil = %v, want a fresh value after %v", got, firstUntil)
	}
	// A second AccountLockedEvent must fire for SIEM.
	var relocked bool
	for _, e := range p.PullEvents() {
		if _, ok := e.(login.AccountLockedEvent); ok {
			relocked = true
			break
		}
	}
	if !relocked {
		t.Error("expected a second AccountLockedEvent on re-lock")
	}
}

// ----- RegisterSuccessfulLogin ----------------------------------------------

func TestLogin_RegisterSuccessfulLogin_ClearsCounter(t *testing.T) {
	t.Parallel()
	p := fresh(t)
	_ = p.PullEvents()

	t0 := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	for i := range 3 {
		p.RegisterFailedLogin(t0.Add(time.Duration(i) * time.Second))
	}
	_ = p.PullEvents() // drain any incidental events

	p.RegisterSuccessfulLogin(now)
	if got := p.FailedLoginCount(); got != 0 {
		t.Errorf("FailedLoginCount = %d, want 0", got)
	}
	if !p.LockedUntil().IsZero() {
		t.Errorf("LockedUntil should be zero, got %v", p.LockedUntil())
	}
	if !p.LastFailedLoginAt().IsZero() {
		t.Errorf("LastFailedLoginAt should be zero, got %v", p.LastFailedLoginAt())
	}
}

func TestLogin_RegisterSuccessfulLogin_AfterFailures_EmitsUnlockEvent(t *testing.T) {
	t.Parallel()
	p := fresh(t)
	_ = p.PullEvents()

	p.RegisterFailedLogin(time.Date(2026, 5, 23, 12, 30, 0, 0, time.UTC))
	_ = p.PullEvents()

	p.RegisterSuccessfulLogin(now)
	events := p.PullEvents()
	var found bool
	for _, e := range events {
		if _, ok := e.(login.AccountUnlockedEvent); ok {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected PersonAccountUnlockedEvent, got %v", events)
	}
}

func TestLogin_RegisterSuccessfulLogin_Clean_NoEvent(t *testing.T) {
	t.Parallel()
	p := fresh(t)
	_ = p.PullEvents()

	// No prior failures — successful login should be a silent no-op
	// (clean accounts don't emit unlock events).
	p.RegisterSuccessfulLogin(now)
	if got := p.PullEvents(); len(got) != 0 {
		t.Errorf("expected 0 events on clean success, got %d", len(got))
	}
}

// ----- IsLocked --------------------------------------------------------------

func TestLogin_IsLocked_RespectsLockedUntil(t *testing.T) {
	t.Parallel()
	p := fresh(t)
	_ = p.PullEvents()

	base := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	for i := 0; i < person.MaxFailedLogins; i++ {
		p.RegisterFailedLogin(base.Add(time.Duration(i) * time.Second))
	}
	lockedAt := base.Add(time.Duration(person.MaxFailedLogins-1) * time.Second)

	// While inside the lockout window — IsLocked returns true.
	if !p.IsLocked(lockedAt.Add(time.Minute)) {
		t.Errorf("IsLocked = false during lockout window")
	}
	// At exactly LockedUntil — boundary uses Before(), so equal time = NOT locked.
	if p.IsLocked(p.LockedUntil()) {
		t.Errorf("IsLocked = true at exact LockedUntil boundary")
	}
	// After LockedUntil — IsLocked returns false.
	if p.IsLocked(p.LockedUntil().Add(time.Second)) {
		t.Errorf("IsLocked = true after lockout expiry")
	}
}

func TestLogin_IsLocked_ZeroLockedUntil_IsNotLocked(t *testing.T) {
	t.Parallel()
	p := fresh(t)
	if p.IsLocked(now) {
		t.Errorf("fresh login should not be locked")
	}
}

// An admin-issued password (a reset or an initial one) clears this login's counter and lock, and
// says so; the member's own change does not touch it (fix round 1, I4: only that company's admin
// reset, or the login's own success, clears it).
func TestLogin_AnAdminIssuedPasswordClearsItsOwnLock(t *testing.T) {
	t.Parallel()
	for name, issue := range map[string]func(l *login.Login) error{
		"reset": func(l *login.Login) error {
			return l.ResetPasswordByAdmin(hash(t, "r"), person.NewSecurityStamp(ids.NewV7()), "admin", now.Add(time.Hour), now)
		},
		"initial": func(l *login.Login) error {
			return l.IssueInitialPassword(hash(t, "i"), person.NewSecurityStamp(ids.NewV7()), "admin", now.Add(time.Hour), now)
		},
	} {
		l := fresh(t)
		for i := range person.MaxFailedLogins {
			l.RegisterFailedLogin(now.Add(time.Duration(i-person.MaxFailedLogins) * time.Second))
		}
		_ = l.PullEvents()
		if err := issue(l); err != nil {
			t.Fatal(err)
		}
		if l.IsLocked(now) || l.FailedLoginCount() != 0 {
			t.Errorf("%s: locked %v, count %d, want cleared", name, l.IsLocked(now), l.FailedLoginCount())
		}
		var unlocked bool
		for _, e := range l.PullEvents() {
			_, ok := e.(login.AccountUnlockedEvent)
			unlocked = unlocked || ok
		}
		if !unlocked {
			t.Errorf("%s: no AccountUnlockedEvent", name)
		}
	}
	l := fresh(t)
	l.RegisterFailedLogin(now)
	if err := l.ChangePassword(hash(t, "own"), person.NewSecurityStamp(ids.NewV7()), now); err != nil {
		t.Fatal(err)
	}
	if l.FailedLoginCount() != 1 {
		t.Errorf("the member's own change moved the counter to %d", l.FailedLoginCount())
	}
}

// ----- PasswordSettled (fix round 3, N1) ------------------------------------

func TestPasswordSettled_OnlyBeforeTheLockoutWindowOfTheAttempt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		setAt time.Time
		want  bool
	}{
		"set just now":              {at, false},
		"set inside the window":     {at.Add(-person.LockoutWindow + time.Second), false},
		"set as the window began":   {at.Add(-person.LockoutWindow), true},
		"set before the window":     {at.Add(-2 * person.LockoutWindow), true},
		"unknown (zero) fails safe": {time.Time{}, false},
	} {
		if got := login.PasswordSettled(c.setAt, at); got != c.want {
			t.Errorf("%s: PasswordSettled = %v, want %v", name, got, c.want)
		}
	}
}

func TestLogin_EveryPasswordWriteStampsItsTime(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	h := hash(t, "")
	by := person.ID("p-admin")
	for name, write := range map[string]func(*login.Login) error{
		"the member's change": func(l *login.Login) error { return l.ChangePassword(h, person.NewSecurityStamp(ids.NewV7()), at) },
		"an admin's reset": func(l *login.Login) error {
			return l.ResetPasswordByAdmin(h, person.NewSecurityStamp(ids.NewV7()), by, at.Add(time.Hour), at)
		},
		"an initial password": func(l *login.Login) error {
			return l.IssueInitialPassword(h, person.NewSecurityStamp(ids.NewV7()), by, at.Add(time.Hour), at)
		},
	} {
		l := fresh(t)
		if !l.PasswordSetAt().IsZero() {
			t.Fatalf("%s: a fresh login has a password time", name)
		}
		if err := write(l); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !l.PasswordSetAt().Equal(at) {
			t.Errorf("%s: PasswordSetAt = %v, want %v", name, l.PasswordSetAt(), at)
		}
	}
}

// ----- RevertFailedLogin (ADR 0079 amendment fix round 2) -------------------

// register counts one failed attempt at now and answers its outcome as the repository's atomic
// statement does, Before included.
func register(l *login.Login, now time.Time) person.LockoutOutcome {
	before := person.LockoutState{FailedCount: l.FailedLoginCount(), LastFailedAt: l.LastFailedLoginAt(), LockedUntil: l.LockedUntil()}
	was := l.IsLocked(now)
	l.RegisterFailedLogin(now)
	return person.LockoutOutcome{FailedCount: l.FailedLoginCount(), LockedUntil: l.LockedUntil(), JustLocked: !was && l.IsLocked(now), Before: before}
}

func TestLogin_RevertFailedLogin_RestoresTheRowTheAttemptFound(t *testing.T) {
	t.Parallel()
	l := fresh(t)
	base := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	for i := range 3 {
		register(l, base.Add(time.Duration(i)*time.Second))
	}
	at := base.Add(time.Minute)
	l.RevertFailedLogin(register(l, at), at, at)
	if l.FailedLoginCount() != 3 || !l.LastFailedLoginAt().Equal(base.Add(2*time.Second)) || !l.LockedUntil().IsZero() {
		t.Fatalf("after the revert: count %d last %v lock %v, want 3, the third failure's time, none",
			l.FailedLoginCount(), l.LastFailedLoginAt(), l.LockedUntil())
	}
	_ = l.PullEvents()

	clean := fresh(t)
	clean.RevertFailedLogin(register(clean, at), at, at)
	if clean.FailedLoginCount() != 0 || !clean.LastFailedLoginAt().IsZero() {
		t.Fatalf("a clean login after the revert: count %d last %v, want untouched", clean.FailedLoginCount(), clean.LastFailedLoginAt())
	}
}

// A later failure counted since: only this attempt's one comes off, the later one stays.
func TestLogin_RevertFailedLogin_AfterALaterFailure_TakesOffOnlyItsOwn(t *testing.T) {
	t.Parallel()
	l := fresh(t)
	at := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	mine := register(l, at)
	later := at.Add(time.Second)
	register(l, later)
	l.RevertFailedLogin(mine, at, at)
	if l.FailedLoginCount() != 1 || !l.LastFailedLoginAt().Equal(later) {
		t.Fatalf("count %d last %v, want the later failure alone", l.FailedLoginCount(), l.LastFailedLoginAt())
	}
}

// The attempt that crossed the threshold lifts its own lock and records the unlock; a lock someone
// else set stays.
func TestLogin_RevertFailedLogin_LiftsOnlyItsOwnLock(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	l := fresh(t)
	for i := range person.MaxFailedLogins - 1 {
		register(l, base.Add(time.Duration(i)*time.Second))
	}
	_ = l.PullEvents()
	at := base.Add(time.Minute)
	crossed := register(l, at)
	if !crossed.JustLocked {
		t.Fatal("the tenth attempt did not lock")
	}
	_ = l.PullEvents()
	lifted := at.Add(time.Second)
	l.RevertFailedLogin(crossed, at, lifted)
	if l.IsLocked(at) || l.FailedLoginCount() != person.MaxFailedLogins-1 {
		t.Fatalf("after reverting its own lock: locked %v count %d, want open at %d", l.IsLocked(at), l.FailedLoginCount(), person.MaxFailedLogins-1)
	}
	evs := l.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("%d events, want the unlock alone", len(evs))
	}
	if ev, ok := evs[0].(login.AccountUnlockedEvent); !ok || !ev.At.Equal(lifted) {
		t.Fatalf("event %#v, want AccountUnlockedEvent at the time of the lift %v", evs[0], lifted)
	}

	other := fresh(t)
	for i := range person.MaxFailedLogins {
		register(other, base.Add(time.Duration(i)*time.Second))
	}
	_ = other.PullEvents()
	inside := register(other, at) // locked by an earlier attempt: not this one's lock
	other.RevertFailedLogin(inside, at, at)
	if !other.IsLocked(at) {
		t.Fatal("a revert lifted a lock it did not set")
	}
	if evs := other.PullEvents(); len(evs) != 0 {
		t.Fatalf("%d events, want none", len(evs))
	}
}

func TestLockoutPolicy_StandardIsThePersonConstants(t *testing.T) {
	t.Parallel()
	want := login.LockoutPolicy{MaxFailures: person.MaxFailedLogins, Window: person.LockoutWindow, LockFor: person.LockoutDuration}
	if got := login.StandardLockoutPolicy(); got != want {
		t.Fatalf("StandardLockoutPolicy = %+v, want %+v", got, want)
	}
}

func TestLogin_RegisterFailedLoginUnder_UsesTheGivenPolicy(t *testing.T) {
	t.Parallel()
	p := fresh(t)
	policy := login.LockoutPolicy{MaxFailures: 3, Window: time.Minute, LockFor: 5 * time.Minute}
	base := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	for i := range 3 {
		p.RegisterFailedLoginUnder(policy, base.Add(time.Duration(i)*time.Second))
	}
	if want := base.Add(2*time.Second + 5*time.Minute); !p.LockedUntil().Equal(want) {
		t.Fatalf("LockedUntil = %v, want %v (three failures lock for five minutes)", p.LockedUntil(), want)
	}
}
