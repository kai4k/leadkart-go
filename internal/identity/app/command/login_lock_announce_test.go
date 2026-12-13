// login_lock_announce_test.go — ADR 0079 amendment fix round 4, R3-1: a lock an attempt set that
// stands is announced exactly once, whatever happens to the request after the registration
// committed it (a cancelled request, a saturated hashing pool, a refused session).

package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// lockEventsOf counts the AccountLockedEvent the fake recorded for the login of id.
func lockEventsOf(events []login.Event, id membership.ID) int {
	n := 0
	for _, e := range events {
		if ev, ok := e.(login.AccountLockedEvent); ok && ev.Owner.MembershipID == id {
			n++
		}
	}
	return n
}

// oneLoginNineFailures is a rig whose person has one Active login, holding plain, with nine
// failed attempts in the window: the next attempt that counts locks it.
func oneLoginNineFailures(t *testing.T, plain string, st tenant.Status) (wiredLoginRig, *person.Person, *membership.Membership) {
	t.Helper()
	rig := newLoginRig(t)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	if st != tenant.StatusUnknown {
		rig.router.statuses = map[tenant.ID]tenant.Status{tn.ID(): st}
	}
	failLogin(t, rig.logins, m, person.MaxFailedLogins-1)
	return rig, p, m
}

// The tenth wrong guess locks the login; the verify that follows its registration fails because
// the caller hung up (the request context is cancelled) or the hashing pool is saturated. The lock
// committed with the registration, so it is announced, once.
func TestLogin_ALockStandsAnnouncedOnceWhenTheVerifyCannotRun(t *testing.T) {
	t.Parallel()
	const plain = "correct horse battery staple"
	cases := map[string]func(cancel context.CancelFunc) error{
		"the request is cancelled": func(cancel context.CancelFunc) error { cancel(); return context.Canceled },
		"the hashing pool is busy": func(context.CancelFunc) error { return argon2.ErrBusy },
	}
	for name, verify := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, p, m := oneLoginNineFailures(t, plain, tenant.StatusUnknown)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := rig.handler.WithPasswordVerifier(func(string, string) error { return verify(cancel) })

			if _, err := h.Handle(ctx, command.LoginCommand{Email: p.Email(), Password: "wrong-guess", DeviceLabel: "t"}); err == nil {
				t.Fatal("an attempt whose verify could not run signed in")
			}
			if !loginOf(t, rig.logins, m.ID()).IsLocked(testNow) {
				t.Fatal("the tenth attempt did not lock the login")
			}
			if n := lockEventsOf(rig.logins.Events, m.ID()); n != 1 {
				t.Fatalf("%d lock events, want exactly 1", n)
			}
			// A later attempt (locked out) announces nothing more.
			if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong-again", DeviceLabel: "t"}); !errors.Is(err, command.ErrAccountLocked) {
				t.Fatalf("an attempt after the lock: %v, want ErrAccountLocked", err)
			}
			if n := lockEventsOf(rig.logins.Events, m.ID()); n != 1 {
				t.Fatalf("%d lock events after a later attempt, want still 1", n)
			}
		})
	}
}

// The tenth attempt is the right password of a company whose members may not sign in: the
// session step refuses it, so the lock the attempt set stands. The caller hangs up as the session
// step begins; the lock is still announced, once.
func TestLogin_ALockStandsAnnouncedOnceWhenTheRequestIsCancelledAtTheSessionStep(t *testing.T) {
	t.Parallel()
	const plain = "correct horse battery staple"
	rig, p, m := oneLoginNineFailures(t, plain, tenant.StatusSuspended)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rig.router.onLoad = cancel

	if _, err := rig.handler.Handle(ctx, command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "t"}); err == nil {
		t.Fatal("a sign-in to a suspended company opened a session")
	}
	if !loginOf(t, rig.logins, m.ID()).IsLocked(testNow) {
		t.Fatal("the refused attempt's lock does not stand")
	}
	if n := lockEventsOf(rig.logins.Events, m.ID()); n != 1 {
		t.Fatalf("%d lock events, want exactly 1", n)
	}
}
