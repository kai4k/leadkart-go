// login_enumeration_test.go — ADR 0068 D12: a failed login must not reveal
// whether the email has an account. Every branch without a usable account runs
// a phantom lockout counter with the real thresholds, and the locked branch
// costs the same as a wrong password. Timing parity is asserted structurally
// (number and target of argon2 verifies), never against a wall-clock threshold.

package command_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// fakePhantomLockout mirrors the Postgres statement's policy (the same one the
// Person aggregate applies): the count restarts when the previous failure is older
// than the window, a lock in force is kept, reaching person.MaxFailedLogins locks
// for person.LockoutDuration. It counts every call it receives and records the
// addresses it was asked about.
type fakePhantomLockout struct {
	mu        sync.Mutex
	rows      map[string]*phantomRow
	calls     int
	registers int
	seen      []string
}

type phantomRow struct {
	count       int
	lastFailed  time.Time
	lockedUntil time.Time
}

func newFakePhantomLockout() *fakePhantomLockout {
	return &fakePhantomLockout{rows: map[string]*phantomRow{}}
}

func (f *fakePhantomLockout) LockedUntil(_ context.Context, e email.Address, now time.Time) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.seen = append(f.seen, e.String())
	if r := f.rows[e.String()]; r != nil && now.Before(r.lockedUntil) {
		return r.lockedUntil, nil
	}
	return time.Time{}, nil
}

func (f *fakePhantomLockout) RegisterFailure(_ context.Context, e email.Address, _ login.LockoutPolicy, now time.Time) (person.LockoutOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.registers++
	f.seen = append(f.seen, e.String())
	r := f.rows[e.String()]
	if r == nil {
		r = &phantomRow{}
		f.rows[e.String()] = r
	}
	elapsed := !r.lastFailed.IsZero() && now.Sub(r.lastFailed) > person.LockoutWindow
	if elapsed {
		r.count = 0
	}
	r.count++
	r.lastFailed = now
	stillLocked := now.Before(r.lockedUntil)
	switch {
	case stillLocked:
	case r.count >= person.MaxFailedLogins:
		r.lockedUntil = now.Add(person.LockoutDuration)
	case elapsed:
		r.lockedUntil = time.Time{}
	}
	return person.LockoutOutcome{FailedCount: r.count, LockedUntil: r.lockedUntil, JustLocked: !stillLocked && now.Before(r.lockedUntil)}, nil
}

func (f *fakePhantomLockout) registerCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.registers
}

func (f *fakePhantomLockout) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type outcome string

const (
	outcomeInvalid outcome = "invalid_credentials"
	outcomeLocked  outcome = "locked"
)

func classify(t *testing.T, err error) outcome {
	t.Helper()
	switch {
	case errors.Is(err, command.ErrAccountLocked):
		if command.LockedUntilFromError(err).IsZero() {
			t.Fatal("locked outcome without a LockedUntil (Retry-After would be blank)")
		}
		return outcomeLocked
	case errors.Is(err, command.ErrInvalidCredentials):
		return outcomeInvalid
	default:
		t.Fatalf("unexpected error %v", err)
		return ""
	}
}

// attempts sends n wrong-password logins for addr and returns each outcome.
func attempts(t *testing.T, h command.LoginHandler, addr email.Address, n int) []outcome {
	t.Helper()
	out := make([]outcome, 0, n)
	for range n {
		_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: "WRONG-password"})
		out = append(out, classify(t, err))
	}
	return out
}

// lockoutSurface is the sequence every branch must produce: invalid for
// attempts 1..MaxFailedLogins-1, locked from the MaxFailedLogins-th on.
func lockoutSurface() []outcome {
	out := make([]outcome, 0, person.MaxFailedLogins+1)
	for range person.MaxFailedLogins - 1 {
		out = append(out, outcomeInvalid)
	}
	return append(out, outcomeLocked, outcomeLocked)
}

func equalOutcomes(a, b []outcome) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func routerFor(p *person.Person, m *membership.Membership) *fakeAuthRouter {
	return &fakeAuthRouter{byEmail: map[email.Address]struct {
		p *person.Person
		m *membership.Membership
	}{p.Email(): {p: p, m: m}}}
}

func someMembership(t *testing.T, p *person.Person) *membership.Membership {
	t.Helper()
	return activeMembership(t, p, newTenantWithSlug(t, "acme"))
}

func TestLogin_UnknownEmail_LocksOnTheSameScheduleAsARealAccount(t *testing.T) {
	t.Parallel()
	addr, _ := email.New("nobody-here@flow.test")
	h := loginHandlerForFailurePaths(t, &fakeAuthRouter{}, persontestRepo(t))
	got := attempts(t, h, addr, person.MaxFailedLogins+1)
	if want := lockoutSurface(); !equalOutcomes(got, want) {
		t.Fatalf("unknown email: %v, want %v", got, want)
	}
	// A different unknown email has its own counter.
	other, _ := email.New("someone-else@flow.test")
	if got := attempts(t, h, other, 1); got[0] != outcomeInvalid {
		t.Fatalf("a fresh unknown email answered %v", got[0])
	}
}

func TestLogin_RealAccountWrongPassword_HasTheSameSurfaceAsUnknownEmail(t *testing.T) {
	t.Parallel()
	for name, withMembership := range map[string]bool{"active membership": true, "no active membership": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newTestPerson(t)
			router := routerFor(p, nil)
			if withMembership {
				router, _ = memberRouter(t, p, "the-real-password")
			}
			h := loginHandlerForFailurePaths(t, router, seedPersonRepo(t, p))
			got := attempts(t, h, p.Email(), person.MaxFailedLogins+1)
			if want := lockoutSurface(); !equalOutcomes(got, want) {
				t.Fatalf("real account: %v, want the unknown-email schedule %v", got, want)
			}
		})
	}
}

// Web contract A-3: every refusal that answers 401 says how many tries are left
// before the pause, and the countdown is the same on every branch (a real account,
// a terminal person, an address with no account), so the number tells a stranger
// nothing about whether the account exists.
func TestLogin_AttemptsLeft_IsTheSameCountdownOnEveryBranch(t *testing.T) {
	t.Parallel()
	want := make([]int, 0, person.MaxFailedLogins-1)
	for n := person.MaxFailedLogins - 1; n >= 1; n-- {
		want = append(want, n)
	}
	// countdown sends MaxFailedLogins-1 attempts; when right is set, the 4th carries the
	// right password (review RG1-C1: for a person who may not sign in it must count like
	// a wrong one and leave the countdown unbroken).
	countdown := func(t *testing.T, h command.LoginHandler, addr email.Address, right ...string) []int {
		t.Helper()
		got := make([]int, 0, len(want))
		for i := range person.MaxFailedLogins - 1 {
			password := "WRONG-password"
			if len(right) > 0 && i == 3 {
				password = right[0]
			}
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: password})
			left, ok := command.AttemptsLeftFromError(err)
			if !ok || !errors.Is(err, command.ErrInvalidCredentials) {
				t.Fatalf("err = %v, want ErrInvalidCredentials carrying the tries left", err)
			}
			got = append(got, left)
		}
		return got
	}
	unknown, _ := email.New("nobody-here@flow.test")
	active := newTestPerson(t)
	noMembership := newTestPerson(t)
	for name, run := range map[string]func(*testing.T) []int{
		"unknown email": func(t *testing.T) []int {
			return countdown(t, loginHandlerForFailurePaths(t, &fakeAuthRouter{}, persontestRepo(t)), unknown)
		},
		"real account": func(t *testing.T) []int {
			router, _ := memberRouter(t, active, "the-real-password")
			return countdown(t, loginHandlerForFailurePaths(t, router, seedPersonRepo(t, active)), active.Email())
		},
		"no active membership": func(t *testing.T) []int {
			return countdown(t, loginHandlerForFailurePaths(t, routerFor(noMembership, nil), seedPersonRepo(t, noMembership)), noMembership.Email())
		},
		"no active membership, right password on the 4th try": func(t *testing.T) []int {
			p := newTestPerson(t)
			return countdown(t, loginHandlerForFailurePaths(t, leftRouter(t, p, "the-real-password"), seedPersonRepo(t, p)), p.Email(), "the-real-password")
		},
		"deactivated": func(t *testing.T) []int {
			p := newPersonInactive(t)
			return countdown(t, loginHandlerForFailurePaths(t, routerFor(p, nil), seedPersonRepo(t, p)), p.Email())
		},
		"globally suspended": func(t *testing.T) []int {
			p := newPersonSuspended(t)
			return countdown(t, loginHandlerForFailurePaths(t, routerFor(p, nil), seedPersonRepo(t, p)), p.Email())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := run(t); !slices.Equal(got, want) {
				t.Fatalf("tries left after each refusal = %v, want %v", got, want)
			}
		})
	}
}

// Review RG1-C1: a person who may sign in but has no active membership must not learn
// whether a password was right. The right password counts like a wrong one (no reset of
// the counter), so the countdown runs on unbroken, and on the attempt that crosses the
// threshold a right password answers exactly what a wrong one does: 423 with the same
// lock end.
func TestLogin_NoActiveMembership_RightPasswordCountsLikeAWrongOne(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	answer := func(t *testing.T, h command.LoginHandler, addr email.Address, password string) (outcome, int, time.Time) {
		t.Helper()
		_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: password})
		o := classify(t, err)
		left, _ := command.AttemptsLeftFromError(err)
		return o, left, command.LockedUntilFromError(err)
	}
	t.Run("countdown never resets", func(t *testing.T) {
		t.Parallel()
		p := newTestPerson(t)
		phantom := newFakePhantomLockout()
		h := loginHandlerWithPhantom(t, leftRouter(t, p, plain), seedPersonRepo(t, p), phantom)
		got := make([]int, 0, 5)
		for _, pw := range []string{"WRONG-1", "WRONG-2", "WRONG-3", plain, "WRONG-4"} {
			o, left, _ := answer(t, h, p.Email(), pw)
			if o != outcomeInvalid {
				t.Fatalf("password %q answered %v, want invalid_credentials", pw, o)
			}
			got = append(got, left)
		}
		if want := []int{9, 8, 7, 6, 5}; !slices.Equal(got, want) {
			t.Fatalf("tries left = %v, want %v (a right password must not reset the count)", got, want)
		}
		if phantom.registerCount() != 5 {
			t.Fatalf("registered attempts = %d, want 5", phantom.registerCount())
		}
	})
	t.Run("the threshold attempt answers the same for right and wrong", func(t *testing.T) {
		t.Parallel()
		tenth := func(t *testing.T, password string) (outcome, time.Time) {
			p := newTestPerson(t)
			h := loginHandlerForFailurePaths(t, leftRouter(t, p, plain), seedPersonRepo(t, p))
			attempts(t, h, p.Email(), person.MaxFailedLogins-1)
			o, _, until := answer(t, h, p.Email(), password)
			return o, until
		}
		wrongO, wrongUntil := tenth(t, "WRONG-password")
		rightO, rightUntil := tenth(t, plain)
		if wrongO != outcomeLocked || rightO != wrongO || !rightUntil.Equal(wrongUntil) {
			t.Fatalf("10th try: right = (%v, %v), wrong = (%v, %v), want both locked with one lock end",
				rightO, rightUntil, wrongO, wrongUntil)
		}
	})
}

func TestLogin_InactiveAndSuspendedPersons_LockLikeAnUnknownEmail(t *testing.T) {
	t.Parallel()
	for name, mk := range map[string]func(*testing.T) *person.Person{
		"inactive":  newPersonInactive,
		"suspended": newPersonSuspended,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := mk(t)
			h := loginHandlerForFailurePaths(t, routerFor(p, nil), seedPersonRepo(t, p))
			if got, want := attempts(t, h, p.Email(), person.MaxFailedLogins+1), lockoutSurface(); !equalOutcomes(got, want) {
				t.Fatalf("%s: %v, want %v", name, got, want)
			}
		})
	}
}

// A person who was locked before being deactivated must not answer 423 on the
// first attempt: that is the one signal an unknown email never produces.
func TestLogin_InactivePersonWithALeftoverRealLock_AnswersLikeAnUnknownEmail(t *testing.T) {
	t.Parallel()
	p := newPersonInactive(t)
	router, l := lockedRouter(t, p, "the-real-password")
	if !l.IsLocked(testNow) {
		t.Fatal("setup: the deactivated person's login is not locked")
	}
	h := loginHandlerForFailurePaths(t, router, seedPersonRepo(t, p))
	if got := attempts(t, h, p.Email(), 1); got[0] != outcomeInvalid {
		t.Fatalf("first attempt on a deactivated, formerly locked account: %v, want invalid_credentials", got[0])
	}
}

// Fix round 12 (item 2) changed this deliberately: every attempt registers
// atomically BEFORE its password is checked, the locked ones included (the phantom
// counter does exactly the same, so the two stay one shape). What must never move
// is the LOCK: it is not extended and a correct password does not clear it.
func TestLogin_LockedRealAccount_CorrectPasswordStaysLocked_LockNeverMoves(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	p := newTestPerson(t)
	router, locked := lockedRouter(t, p, plain)
	before, until := locked.FailedLoginCount(), locked.LockedUntil()
	h := loginHandlerForFailurePaths(t, router, seedPersonRepo(t, p))
	_, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain})
	if classify(t, err) != outcomeLocked {
		t.Fatalf("got %v, want locked", err)
	}
	after := loginOf(t, router.credentials(), locked.MembershipID())
	if !after.LockedUntil().Equal(until) || !after.IsLocked(testNow) {
		t.Fatalf("a locked attempt moved the lock: lockedUntil %v -> %v", until, after.LockedUntil())
	}
	if after.FailedLoginCount() != before+1 {
		t.Fatalf("a locked attempt registered %d attempts, want exactly one (%d -> %d)",
			after.FailedLoginCount()-before, before, after.FailedLoginCount())
	}
}

func TestLogin_RealAccounts_NeverTouchThePhantomCounter(t *testing.T) {
	t.Parallel()
	p := newTestPerson(t)
	phantom := newFakePhantomLockout()
	router, _ := memberRouter(t, p, "the-real-password")
	h := loginHandlerWithPhantom(t, router, seedPersonRepo(t, p), phantom)
	attempts(t, h, p.Email(), person.MaxFailedLogins+1)
	if n := phantom.callCount(); n != 0 {
		t.Fatalf("the phantom counter was consulted %d times for a real account", n)
	}
}

// Timing parity by structure: every failure branch costs exactly the verify floor
// ([command.SignInVerifyFloor] argon2 verifies, ADR 0079 owner ruling 2026-12-14), and
// only the wrong-password branches verify against the real hash.
func TestLogin_EveryFailureBranchRunsTheVerifyFloor_RealHashOnlyForWrongPasswords(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	type rig struct {
		router command.AuthRouter
		repo   person.Repository
		p      *person.Person // nil = unknown email
		hash   string         // the real hash of the person's login ("" = none)
		warmup int            // failed attempts to send first (reaches the phantom lock)
	}
	realAccount := func(t *testing.T, p *person.Person, m *membership.Membership) rig {
		router := routerFor(p, m)
		r := rig{router: router, repo: seedPersonRepo(t, p), p: p}
		if m != nil {
			r.hash = router.givePassword(t, m, plain).PasswordHash().String()
		}
		return r
	}
	for _, b := range []struct {
		name     string
		build    func(t *testing.T) rig
		password string
		realHash bool // the single verify targets the Person's real hash
	}{
		{"wrong password", func(t *testing.T) rig {
			p := newTestPerson(t)
			return realAccount(t, p, someMembership(t, p))
		}, "WRONG", true},
		{"locked real account, correct password", func(t *testing.T) rig {
			p := newTestPerson(t)
			m := someMembership(t, p)
			r := realAccount(t, p, m)
			failLogin(t, r.router.(*fakeAuthRouter).credentials(), m, person.MaxFailedLogins)
			return r
		}, plain, false},
		{"locked real account, wrong password", func(t *testing.T) rig {
			p := newTestPerson(t)
			m := someMembership(t, p)
			r := realAccount(t, p, m)
			failLogin(t, r.router.(*fakeAuthRouter).credentials(), m, person.MaxFailedLogins)
			return r
		}, "WRONG", false},
		// ADR 0079 amendment: a password is a membership's login's, so a person with no current
		// membership has none to check: the dummy.
		{"no current membership, wrong password", func(t *testing.T) rig {
			return realAccount(t, newTestPerson(t), nil)
		}, "WRONG", false},
		// A terminal person's attempt verifies against the REAL hash (web contract A-2: a
		// correct password is answered ErrAccountSuspended): still the floor, same cost.
		{"inactive", func(t *testing.T) rig {
			p := newPersonInactive(t)
			return realAccount(t, p, someMembership(t, p))
		}, plain, true},
		{"globally suspended", func(t *testing.T) rig {
			p := newPersonSuspended(t)
			return realAccount(t, p, someMembership(t, p))
		}, plain, true},
		{"unknown email", func(t *testing.T) rig {
			return rig{router: &fakeAuthRouter{}, repo: persontestRepo(t)}
		}, plain, false},
		{"unknown email, already phantom-locked", func(t *testing.T) rig {
			return rig{router: &fakeAuthRouter{}, repo: persontestRepo(t), warmup: person.MaxFailedLogins}
		}, plain, false},
	} {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			r := b.build(t)
			addr, _ := email.New("nobody-here@flow.test")
			if r.p != nil {
				addr = r.p.Email()
			}
			var targets []string
			h := loginHandlerForFailurePaths(t, r.router, r.repo).WithPasswordVerifier(func(pw, enc string) error {
				targets = append(targets, enc)
				return argon2.Verify(pw, enc)
			})
			attempts(t, h, addr, r.warmup)
			targets = nil
			if _, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: b.password}); err == nil {
				t.Fatal("login unexpectedly succeeded")
			}
			if len(targets) != command.SignInVerifyFloor {
				t.Fatalf("%d password verifies, want exactly %d (timing parity)", len(targets), command.SignInVerifyFloor)
			}
			if usedReal := r.hash != "" && slices.Contains(targets, r.hash); usedReal != b.realHash {
				t.Fatalf("verify against the real hash = %v, want %v", usedReal, b.realHash)
			}
		})
	}
}

// An address with no account answers, locks and costs the same whatever device token it carries (a token
// signed for that very address included: a valid token proves nothing about an account), and no browser row
// is ever written for it: the phantom counter is the only counter it touches.
func TestLogin_UnknownAddressWithAnyDeviceTokenIsTheUnknownAddressSchedule(t *testing.T) {
	t.Parallel()
	for name, mint := range map[string]func(r knownRig, addr email.Address) command.DeviceToken{
		"none": func(knownRig, email.Address) command.DeviceToken { return "" },
		"signed for the address": func(r knownRig, addr email.Address) command.DeviceToken {
			return command.DeviceToken(r.issuer.IssueDeviceToken(addr, mustDeviceID(t)))
		},
		"malformed": func(knownRig, email.Address) command.DeviceToken { return "v1.a.b.c" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newKnownRig(t)
			addr, _ := email.New("nobody-" + strings.ReplaceAll(name, " ", "-") + "@flow.test")
			token := mint(r, addr)
			spy := &verifySpy{}
			h := r.handler.WithPasswordVerifier(spy.verify)
			var got []outcome
			for range person.MaxFailedLogins + 1 {
				_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: "WRONG-password", DeviceToken: token})
				got = append(got, classify(t, err))
			}
			if want := lockoutSurface(); !equalOutcomes(got, want) {
				t.Fatalf("%v, want the unknown-email schedule %v", got, want)
			}
			if n := len(spy.snapshot()); n != person.MaxFailedLogins+1 {
				t.Fatalf("%d verifies, want one per attempt", n)
			}
			if r.devices.Calls() != 0 || r.devices.Rows() != 0 {
				t.Fatalf("an address with no account touched a browser row (%d statements, %d rows)", r.devices.Calls(), r.devices.Rows())
			}
		})
	}
}
