package crmlead_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// LVR-M7: the one exactly-one-actor check of the CRM's moves trims both ids and refuses nobody, both,
// and a non-UUID, for the lead, the reminder and the assignment-history row alike.
func TestNewMovedBy_ExactlyOneTrimmedActor(t *testing.T) {
	t.Parallel()
	got, err := crmlead.NewMovedBy("  "+tidMemManager+" ", "  ")
	if err != nil || got != (crmlead.MovedBy{Member: tidMemManager}) {
		t.Fatalf("a padded member: %+v %v", got, err)
	}
	if got, err := crmlead.NewMovedBy("", tidMemManager); err != nil || got.Operator != tidMemManager || got.Member != "" {
		t.Fatalf("an operator: %+v %v", got, err)
	}
	for name, by := range map[string][2]string{"nobody": {" ", ""}, "both": {tidMemManager, tidMemManager}, "not a uuid": {"ravi", ""}} {
		if _, err := crmlead.NewMovedBy(by[0], by[1]); !errors.Is(err, crmlead.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

// ADR 0077: a move made by platform staff names the operator and no member, so a handover the platform
// started is never stamped with the leaver; nobody, or both, is refused.
func TestAssignInBatchAs_StaffNamesTheOperatorAndNoMember(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.AssignInBatchAs(tidMemSalesA, "", tidMemManager, "Left the company", "", fixedNow); err != nil {
		t.Fatalf("AssignInBatchAs: %v", err)
	}
	ev, ok := l.PullEvents()[0].(crmlead.AssignedEvent)
	if !ok || ev.AssignedByMembershipID != "" || ev.ActOperatorID != tidMemManager {
		t.Fatalf("event: %+v, want no member and the operator", ev)
	}
	for name, by := range map[string][2]string{
		"nobody": {"", ""},
		"both":   {tidMemManager, tidMemManager},
	} {
		if err := newLead(t).AssignInBatchAs(tidMemSalesA, by[0], by[1], "", "", fixedNow); !errors.Is(err, crmlead.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}
