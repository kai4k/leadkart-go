package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
)

// The password-work gate bounds each sign-in per PERSON, never per address (owner rule
// 2026-11-29): the login names the canonical email to the gate before it takes a slot,
// for a known and an unknown address alike (no existence oracle), so one person's checks
// queue behind each other while forty people behind one address only share the pool.
func TestLogin_TheGateIsAskedPerPersonNotPerAddress(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	const plain = "correct horse battery staple"
	known := newPersonWithPassword(t, plain)
	tn := newTenantWithSlug(t, "acme")
	seedLoginCandidate(t, rig, known, activeMembership(t, known, tn))
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}

	gate := argon2.NewGate(16, time.Second, argon2.WithPerPerson(1), argon2.WithMaxWaiting(0))
	var seen []string
	h := rig.handler.WithGateAcquire(func(ctx context.Context) (func(), error) {
		// Probe the gate with the login's own context: a second check of the same person
		// while this one holds its slot is refused (no line here), another person's is not.
		release, err := gate.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		second, again := gate.Acquire(ctx)
		if again == nil {
			second()
			seen = append(seen, "unbounded")
		} else {
			seen = append(seen, "bounded")
		}
		return release, nil
	})

	unknown, _ := email.New("nobody-ever@example.test")
	office := argon2.WithClient(t.Context(), "198.51.100.1")
	for _, addr := range []email.Address{known.Email(), unknown} {
		_, _ = h.Handle(office, command.LoginCommand{Email: addr, Password: plain, DeviceLabel: "d"})
	}
	if len(seen) != 2 || seen[0] != "bounded" || seen[1] != "bounded" {
		t.Fatalf("the gate saw %v, want both sign-ins (known and unknown) bounded per person", seen)
	}

	// Two different people from the one office address each get a slot at once.
	release, err := gate.Acquire(argon2.WithPerson(office, "someone-else"))
	if err != nil {
		t.Fatalf("another person from the same address: %v", err)
	}
	release()
}
