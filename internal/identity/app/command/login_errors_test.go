package command

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"testing"
	"time"
)

// Pre-flight F12, as amended (ADR 0079 amendment, 2026-12-09: a login is (company, email), so a
// join never asks whether the person keeps a login elsewhere): lockReturning answers the person
// read under their row lock and their current memberships, never refusing for them. A caller that
// already holds the person by id asks with a zero address and skips the address check; a join by
// address is refused only when the person no longer has it (errJoiningPersonChanged).
func TestLockReturning_AnswersThePersonAndTheirCurrentCompanies(t *testing.T) {
	t.Parallel()
	const (
		here  = tenancy.ID("0190b000-0000-7000-8000-000000000001")
		there = tenancy.ID("0190b000-0000-7000-8000-000000000002")
		pid   = person.ID("0190b000-0000-7000-8000-000000000003")
	)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	addr, err := email.New("returning@lock.test")
	if err != nil {
		t.Fatal(err)
	}
	p, err := person.New(pid, addr, "Re", "Turning", now)
	if err != nil {
		t.Fatal(err)
	}
	persons := persontest.NewFakeRepository()
	if err := persons.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	members := membershiptest.NewFakeRepository()
	add := func(id string, tid tenancy.ID, s membership.Status) {
		if err := members.Add(t.Context(), membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(id), PersonID: pid, TenantID: tid, Status: s, JoinedAt: now})); err != nil {
			t.Fatal(err)
		}
	}
	add("0190b000-0000-7000-8000-000000000010", here, membership.StatusActive)
	add("0190b000-0000-7000-8000-000000000011", there, membership.StatusInactive)

	for _, a := range []email.Address{{}, addr} {
		back, err := lockReturning(t.Context(), persons, members, pid, a)
		if err != nil || back.person == nil || back.person.ID() != pid {
			t.Fatalf("address %q: %+v %v, want the person", a, back, err)
		}
		if !membership.CurrentIn(back.current, here) || !membership.CurrentIn(back.current, there) {
			t.Fatalf("address %q: current %+v, want both companies", a, back.current)
		}
	}
	moved, err := email.New("moved@lock.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockReturning(t.Context(), persons, members, pid, moved); !errors.Is(err, errJoiningPersonChanged) {
		t.Fatalf("an address the person no longer has: %v, want errJoiningPersonChanged", err)
	}
}
