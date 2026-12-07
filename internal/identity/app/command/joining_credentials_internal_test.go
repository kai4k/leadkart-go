package command

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Pre-flight F12: a caller that already holds the person by id (a departure, an activation) asks
// lockReturning with a zero address only where else the person is Active: no address check and no
// ErrEmailHasActiveMembership, and the joining company's own membership does not count.
func TestLockReturning_ZeroAddressSkipsTheAddressCheck(t *testing.T) {
	t.Parallel()
	const (
		here  = tenant.ID("0190b000-0000-7000-8000-000000000001")
		there = tenant.ID("0190b000-0000-7000-8000-000000000002")
		pid   = person.ID("0190b000-0000-7000-8000-000000000003")
	)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	addr, err := email.New("returning@lock.test")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := person.NewPasswordHash("$argon2id$v=19$m=65536,t=3,p=4$YWJjZGVmZ2g$ZS1zdHViLWhhc2gtdGVzdC1maXh0dXJlLW9ubHk")
	if err != nil {
		t.Fatal(err)
	}
	p, err := person.New(pid, addr, "Re", "Turning", hash, now)
	if err != nil {
		t.Fatal(err)
	}
	persons := persontest.NewFakeRepository()
	if err := persons.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	members := membershiptest.NewFakeRepository()
	add := func(id string, tid tenant.ID, s membership.Status) {
		if err := members.Add(t.Context(), membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(id), PersonID: pid, TenantID: tid, Status: s, JoinedAt: now})); err != nil {
			t.Fatal(err)
		}
	}
	add("0190b000-0000-7000-8000-000000000010", here, membership.StatusActive)

	back, err := lockReturning(t.Context(), persons, members, pid, email.Address{}, here)
	if err != nil || back.activeElsewhere || back.person == nil || back.person.ID() != pid {
		t.Fatalf("active only in the joining company: %+v %v, want the person and not active elsewhere", back, err)
	}
	if _, err := lockReturning(t.Context(), persons, members, pid, addr, here); !errors.Is(err, ErrEmailHasActiveMembership) {
		t.Fatalf("with the typed address: %v, want ErrEmailHasActiveMembership", err)
	}

	add("0190b000-0000-7000-8000-000000000011", there, membership.StatusLeft)
	err = members.UpdateByID(t.Context(), there, "0190b000-0000-7000-8000-000000000011", func(m *membership.Membership) (bool, error) {
		return true, m.Reactivate(now)
	})
	if err != nil {
		t.Fatal(err)
	}
	back, err = lockReturning(t.Context(), persons, members, pid, email.Address{}, here)
	if err != nil || !back.activeElsewhere {
		t.Fatalf("active in another company: %+v %v, want activeElsewhere and no refusal", back, err)
	}
}
