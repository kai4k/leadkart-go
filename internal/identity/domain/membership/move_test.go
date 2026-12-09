package membership_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// ADR 0079 amendment, goal 5: a company's email change moves only its membership to the person
// with the new address; the person it leaves keeps every other company.
func TestMoveToPerson_MovesOnlyThisMembershipAndRecordsHow(t *testing.T) {
	t.Parallel()
	from, to, admin := newPersonID(t), newPersonID(t), newPersonID(t)
	m, err := membership.New(newMembershipID(t), from, newTenantID(t), "", testNow)
	if err != nil {
		t.Fatal(err)
	}
	_ = m.PullEvents()
	how := membership.EmailMove{OldEmail: "old@x.test", NewEmail: "new@x.test", By: admin, RequestID: "req"}
	if err := m.MoveToPerson(to, how, testNow); err != nil {
		t.Fatalf("MoveToPerson: %v", err)
	}
	if m.PersonID() != to {
		t.Fatalf("person %v, want %v", m.PersonID(), to)
	}
	evs := m.PullEvents()
	ev, ok := evs[0].(membership.MovedToPersonEvent)
	if len(evs) != 1 || !ok || ev.FromPersonID != from || ev.ToPersonID != to || ev.OldEmail != "old@x.test" ||
		ev.NewEmail != "new@x.test" || ev.By != admin || ev.RequestID != "req" || ev.TenantID != m.TenantID() {
		t.Fatalf("events %#v", evs)
	}
}

func TestMoveToPerson_Refusals(t *testing.T) {
	t.Parallel()
	how := membership.EmailMove{OldEmail: "o@x.test", NewEmail: "n@x.test", By: newPersonID(t)}
	fresh := func() *membership.Membership {
		m, err := membership.New(newMembershipID(t), newPersonID(t), newTenantID(t), "", testNow)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := fresh()
	for name, err := range map[string]error{
		"no person":      fresh().MoveToPerson("", how, testNow),
		"the same":       m.MoveToPerson(m.PersonID(), how, testNow),
		"no author":      fresh().MoveToPerson(newPersonID(t), membership.EmailMove{OldEmail: "o", NewEmail: "n"}, testNow),
		"no old address": fresh().MoveToPerson(newPersonID(t), membership.EmailMove{NewEmail: "n", By: how.By}, testNow),
	} {
		if !errors.Is(err, membership.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	left := fresh()
	if err := left.MarkLeft("gone", membership.HandoverPlan{}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := left.MoveToPerson(newPersonID(t), how, testNow); !errors.Is(err, membership.ErrLeft) {
		t.Errorf("left: %v, want ErrLeft", err)
	}
}
