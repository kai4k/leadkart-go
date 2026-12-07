package command

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Pre-flight F12: lockReturning answers where else the person is Active (the joining company's own
// membership does not count) and never refuses for it (ADR 0079: a person Active elsewhere joins
// with their login). A caller that already holds the person by id (a departure, an activation)
// asks with a zero address and skips the address check; a join by address is refused only when
// the person no longer has it (errJoiningPersonChanged).
func TestLockReturning_AnswersWhereElseThePersonIsActive(t *testing.T) {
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
	if back, err := lockReturning(t.Context(), persons, members, pid, addr, here); err != nil || back.activeElsewhere {
		t.Fatalf("with the typed address: %+v %v, want the person and not active elsewhere", back, err)
	}
	moved, err := email.New("moved@lock.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockReturning(t.Context(), persons, members, pid, moved, here); !errors.Is(err, errJoiningPersonChanged) {
		t.Fatalf("an address the person no longer has: %v, want errJoiningPersonChanged", err)
	}

	add("0190b000-0000-7000-8000-000000000011", there, membership.StatusLeft)
	err = members.UpdateByID(t.Context(), there, "0190b000-0000-7000-8000-000000000011", func(m *membership.Membership) (bool, error) {
		return true, m.Reactivate(now)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []email.Address{{}, addr} {
		back, err = lockReturning(t.Context(), persons, members, pid, a, here)
		if err != nil || !back.activeElsewhere {
			t.Fatalf("active in another company (address %q): %+v %v, want activeElsewhere and no refusal", a, back, err)
		}
	}
}

// Owner decision 2026-12-08 (review C1(a), M9): keepsLogin is a credential held AND a current
// membership (Active or Inactive) elsewhere; activeElsewhere stays Active-only (the departure's
// temporary-password decision).
func TestLockReturning_KeepsTheLoginOfAPersonCurrentElsewhere(t *testing.T) {
	t.Parallel()
	const (
		here  = tenant.ID("0190b000-0000-7000-8000-000000000001")
		there = tenant.ID("0190b000-0000-7000-8000-000000000002")
	)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	hash, err := person.NewPasswordHash("$argon2id$v=19$m=65536,t=3,p=4$YWJjZGVmZ2g$ZS1zdHViLWhhc2gtdGVzdC1maXh0dXJlLW9ubHk")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name                       string
		credential                 bool
		elsewhere                  membership.Status
		wantKeeps, wantActiveThere bool
	}{
		{"active elsewhere", true, membership.StatusActive, true, true},
		{"switched off elsewhere", true, membership.StatusInactive, true, false},
		{"left elsewhere", true, membership.StatusLeft, false, false},
		{"switched off elsewhere, no credential yet", false, membership.StatusInactive, false, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pid := person.ID(fmt.Sprintf("0190b000-0000-7000-8000-0000000001%02d", i))
			addr, err := email.New(fmt.Sprintf("keeps-%d@lock.test", i))
			if err != nil {
				t.Fatal(err)
			}
			var p *person.Person
			if tc.credential {
				p, err = person.New(pid, addr, "Ke", "Eps", hash, now)
			} else {
				p, err = person.NewAwaitingActivation(pid, addr, "Ke", "Eps", now)
			}
			if err != nil {
				t.Fatal(err)
			}
			persons := persontest.NewFakeRepository()
			if err := persons.Add(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			members := membershiptest.NewFakeRepository()
			if err := members.Add(t.Context(), membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(fmt.Sprintf("0190b000-0000-7000-8000-0000000002%02d", i)),
				PersonID: pid, TenantID: there, Status: tc.elsewhere, JoinedAt: now})); err != nil {
				t.Fatal(err)
			}
			back, err := lockReturning(t.Context(), persons, members, pid, email.Address{}, here)
			if err != nil {
				t.Fatal(err)
			}
			if back.keepsLogin != tc.wantKeeps || back.activeElsewhere != tc.wantActiveThere {
				t.Fatalf("keepsLogin %v activeElsewhere %v, want %v %v", back.keepsLogin, back.activeElsewhere, tc.wantKeeps, tc.wantActiveThere)
			}
		})
	}
}
