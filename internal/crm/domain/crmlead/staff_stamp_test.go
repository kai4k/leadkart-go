package crmlead_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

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
