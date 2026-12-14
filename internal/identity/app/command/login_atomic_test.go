// login_atomic_test.go — ADR 0068 D12 after the atomic-counter round: what the
// handler asks of its collaborators (verify arguments, one clock read after the
// verify, a refusal answered the same on every branch) and the Person-side
// behaviours the atomic statement must keep. The concurrency itself is proven
// against Postgres in login_concurrency_integration_test.go.

package command_test

import (
	"context"
	"errors"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// verifyCall is one argument pair the handler gave its password verifier.
type verifyCall struct{ password, encoded string }

type verifySpy struct {
	mu    sync.Mutex
	calls []verifyCall
	// err, when set, is what every verify answers instead of running.
	err error
	// onVerify runs after each recorded call (a test's stand-in for argon2 time).
	onVerify func()
}

func (s *verifySpy) verify(password, encoded string) error {
	s.mu.Lock()
	s.calls = append(s.calls, verifyCall{password, encoded})
	f, err := s.onVerify, s.err
	s.mu.Unlock()
	if f != nil {
		f()
	}
	if err != nil {
		return err
	}
	return argon2.Verify(password, encoded)
}

func (s *verifySpy) snapshot() []verifyCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]verifyCall(nil), s.calls...)
}

// handlerWith builds a failure-path handler over caller-supplied clock, dummy
// hash and phantom counter (loginHandlerWithPhantom fixes the first two).
func handlerWith(t *testing.T, router command.AuthRouter, persons person.Repository, phantom command.PhantomFailureCounter, dummy string, now func() time.Time) command.LoginHandler {
	t.Helper()
	logins := logintest.NewFakeRepository()
	if f, ok := router.(*fakeAuthRouter); ok {
		logins = f.credentials()
	}
	return command.NewLoginHandler(router, logins, nil, nil, persons, nil, nil, now, 0, 0, dummy,
		func() refreshtoken.FamilyID { return refreshtoken.FamilyID("never-minted-on-failure") }, phantom, fakeUoW{})
}

// Every branch that has no real hash to check runs its one verify against the
// handler's dummy hash WITH THE PASSWORD THE CALLER SENT, [command.SignInVerifyFloor] times
// (ADR 0079, owner ruling 2026-12-14): a verify of some other
// string would be cheaper or costlier and tell the branches apart. Counting the
// calls (the sibling test) cannot catch that; the arguments can.
func TestLogin_DummyVerifyUsesTheDummyHashAndTheSuppliedPassword(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	dummy, err := argon2.Hash("the-dummy-secret")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		name     string
		build    func(t *testing.T) (command.AuthRouter, person.Repository, email.Address)
		password string
	}{
		{"locked real account, correct password", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newTestPerson(t)
			router, _ := lockedRouter(t, p, plain)
			return router, seedPersonRepo(t, p), p.Email()
		}, plain},
		{"locked real account, wrong password", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newTestPerson(t)
			router, _ := lockedRouter(t, p, plain)
			return router, seedPersonRepo(t, p), p.Email()
		}, "WRONG-1"},
		{"unknown email", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			a, _ := email.New("nobody-here@flow.test")
			return &fakeAuthRouter{}, persontestRepo(t), a
		}, "WRONG-2"},
	} {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			router, repo, addr := b.build(t)
			spy := &verifySpy{}
			h := handlerWith(t, router, repo, newFakePhantomLockout(), dummy, func() time.Time { return testNow }).
				WithPasswordVerifier(spy.verify)
			if _, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: b.password}); err == nil {
				t.Fatal("login unexpectedly succeeded")
			}
			got := spy.snapshot()
			if len(got) != command.SignInVerifyFloor {
				t.Fatalf("%d verifies, want %d (the floor)", len(got), command.SignInVerifyFloor)
			}
			for _, v := range got {
				if v.password != b.password || v.encoded != dummy {
					t.Fatalf("verify(%q, <dummy=%v>), want (%q, dummy hash)", v.password, v.encoded == dummy, b.password)
				}
			}
		})
	}
}

// A real account's wrong password verifies the supplied password against ITS hash.
// So does a deactivated or globally suspended person's (web contract A-2: only the
// real hash can say the password is right, and then the answer is ErrAccountSuspended).
func TestLogin_WrongPasswordVerifiesTheSuppliedPasswordAgainstTheRealHash(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	for name, mk := range map[string]func(*testing.T) *person.Person{
		"real account":       newTestPerson,
		"deactivated":        newPersonInactive,
		"globally suspended": newPersonSuspended,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := mk(t)
			spy := &verifySpy{}
			router, hash := memberRouter(t, p, plain)
			h := loginHandlerForFailurePaths(t, router, seedPersonRepo(t, p)).WithPasswordVerifier(spy.verify)
			if _, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "WRONG-5"}); !errors.Is(err, command.ErrInvalidCredentials) {
				t.Fatalf("err = %v", err)
			}
			// One login: exactly one verify, against its real hash, and no padding (the floor is
			// one, ADR 0079 owner ruling 2026-12-14).
			got := spy.snapshot()
			if len(got) != 1 || got[0].password != "WRONG-5" || got[0].encoded != hash {
				t.Fatalf("verify calls = %+v, want exactly one, the supplied password against the real hash", got)
			}
		})
	}
}

// A correct password with nine failures behind it still signs in and clears the
// counter: the lock is reached on the TENTH failure, and a success resets.
func TestLogin_CorrectPasswordAtNineFailuresSucceedsAndResetsTheCounter(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	rig := newLoginRig(t)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	for range person.MaxFailedLogins - 1 {
		if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "WRONG-6"}); !errors.Is(err, command.ErrInvalidCredentials) {
			t.Fatalf("failure: %v", err)
		}
	}
	if got := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); got != person.MaxFailedLogins-1 {
		t.Fatalf("failed count before the correct login = %d, want %d", got, person.MaxFailedLogins-1)
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "test"}); err != nil {
		t.Fatalf("the correct password at %d failures was refused: %v", person.MaxFailedLogins-1, err)
	}
	if l := loginOf(t, rig.logins, m.ID()); l.FailedLoginCount() != 0 || l.IsLocked(testNow) {
		t.Fatalf("after success: count=%d locked=%v, want 0 / unlocked", l.FailedLoginCount(), l.IsLocked(testNow))
	}
}

// The clock is read ONCE, after the verify, on the real and the phantom branch:
// the tenth failure's lock then starts at the same offset from the verify on both,
// so Retry-After and the lock length match to the second. A path that read the
// clock before the verify would differ by exactly the verify's duration.
func TestLogin_RealAndPhantomLocksStartAtTheSameInstantRelativeToTheVerify(t *testing.T) {
	t.Parallel()
	dummy, err := argon2.Hash("dummy-for-clock-test")
	if err != nil {
		t.Fatal(err)
	}
	const verifyTime = 7 * time.Second
	run := func(real bool) time.Duration {
		var mu sync.Mutex
		clock := testNow
		now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
		spy := &verifySpy{onVerify: func() { mu.Lock(); clock = clock.Add(verifyTime); mu.Unlock() }}
		var router command.AuthRouter = &fakeAuthRouter{}
		repo := persontestRepo(t)
		addr, _ := email.New("clock-test@flow.test")
		if real {
			p := newTestPerson(t)
			r, _ := memberRouter(t, p, "the-real-password")
			router, repo, addr = r, seedPersonRepo(t, p), p.Email()
		}
		h := handlerWith(t, router, repo, newFakePhantomLockout(), dummy, now).WithPasswordVerifier(spy.verify)
		var until time.Time
		var lastVerifyEnd time.Time
		for range person.MaxFailedLogins {
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: "WRONG-7"})
			mu.Lock()
			lastVerifyEnd = clock
			mu.Unlock()
			if errors.Is(err, command.ErrAccountLocked) {
				until = command.LockedUntilFromError(err)
			}
		}
		if until.IsZero() {
			t.Fatalf("real=%v: never locked", real)
		}
		return until.Add(-person.LockoutDuration).Sub(lastVerifyEnd)
	}
	realOffset, phantomOffset := run(true), run(false)
	if realOffset != phantomOffset {
		t.Fatalf("the lock starts %v after the last verify on a real account and %v on an unknown address", realOffset, phantomOffset)
	}
}

// When the password work cannot start (the gate is saturated) EVERY branch answers
// the same refusal, and none of them counts an attempt: a refusal that only the
// unknown-email (or only the real-account) branch gave would be an oracle. The slot
// is taken BEFORE the attempt is registered (fix round 12, item 2), so the refusal
// is injected at the acquisition; the assertions are unchanged.
func TestLogin_AGateRefusalIsTheSameOnEveryBranchAndCountsNothing(t *testing.T) {
	t.Parallel()
	for _, b := range []struct {
		name  string
		build func(t *testing.T) (command.AuthRouter, person.Repository, email.Address)
	}{
		{"real account, wrong password", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newTestPerson(t)
			router, _ := memberRouter(t, p, "the-real-password")
			return router, seedPersonRepo(t, p), p.Email()
		}},
		{"real account, no membership", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newTestPerson(t)
			return routerFor(p, nil), seedPersonRepo(t, p), p.Email()
		}},
		{"locked real account", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newTestPerson(t)
			router, _ := lockedRouter(t, p, "the-real-password")
			return router, seedPersonRepo(t, p), p.Email()
		}},
		{"unknown email", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			a, _ := email.New("nobody-here@flow.test")
			return &fakeAuthRouter{}, persontestRepo(t), a
		}},
		{"deactivated", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newPersonInactive(t)
			return routerFor(p, nil), seedPersonRepo(t, p), p.Email()
		}},
	} {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			router, repo, addr := b.build(t)
			before := loginCounts(router)
			phantom := newFakePhantomLockout()
			spy := &verifySpy{}
			h := loginHandlerWithPhantom(t, router, repo, phantom).WithPasswordVerifier(spy.verify).
				WithGateAcquire(func(context.Context) (func(), error) { return nil, argon2.ErrBusy })
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: "WRONG-8"})
			if !errors.Is(err, argon2.ErrBusy) {
				t.Fatalf("err = %v, want argon2.ErrBusy on every branch", err)
			}
			if phantom.registerCount() != 0 {
				t.Fatalf("a refused attempt registered %d phantom failures", phantom.registerCount())
			}
			if after := loginCounts(router); !maps.Equal(after, before) {
				t.Fatalf("a refused attempt moved a login's counter: %v -> %v", before, after)
			}
		})
	}
}

// A request that is gone before its slot is taken is a refusal too, not a wrong
// password: nothing was registered. (A request that goes away MID-verify had
// started its work and is counted: the attempt was registered before the verify.)
func TestLogin_ACancelledRequestIsNotCountedAsAFailedAttempt(t *testing.T) {
	t.Parallel()
	p := newTestPerson(t)
	repo := seedPersonRepo(t, p)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	router, _ := memberRouter(t, p, "the-real-password")
	h := loginHandlerForFailurePaths(t, router, repo).
		WithGateAcquire(func(ctx context.Context) (func(), error) { return nil, ctx.Err() })
	_, err := h.Handle(ctx, command.LoginCommand{Email: p.Email(), Password: "WRONG-9"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if n := onlyLoginCount(t, router); n != 0 {
		t.Fatalf("a cancelled request counted as a failure: %d", n)
	}
}

func TestLogin_ARequestCancelledMidVerifyIsCountedOnce(t *testing.T) {
	t.Parallel()
	p := newTestPerson(t)
	repo := seedPersonRepo(t, p)
	ctx, cancel := context.WithCancel(t.Context())
	spy := &verifySpy{onVerify: cancel, err: context.Canceled}
	router, _ := memberRouter(t, p, "the-real-password")
	h := loginHandlerForFailurePaths(t, router, repo).WithPasswordVerifier(spy.verify)
	_, err := h.Handle(ctx, command.LoginCommand{Email: p.Email(), Password: "WRONG-9"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if n := onlyLoginCount(t, router); n != 1 {
		t.Fatalf("a request cancelled mid-verify was registered %d times, want exactly once", n)
	}
}

// onlyLoginCount is the failed-attempt count of the router's one login.
func onlyLoginCount(t *testing.T, router *fakeAuthRouter) int {
	t.Helper()
	counts := loginCounts(router)
	if len(counts) != 1 {
		t.Fatalf("%d logins, want one", len(counts))
	}
	for _, n := range counts {
		return n
	}
	return 0
}
