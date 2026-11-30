package reminder_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// ADR 0077: a reminder moved by platform staff names the operator and no member.
func TestReminder_ReassignByStaffNamesTheOperatorAndNoMember(t *testing.T) {
	t.Parallel()
	const newOwner = "01923400-0000-7000-8000-aaaaaaaa0009"
	r, err := reminder.NewManualReminder(testReminderID, testTenantID, testLeadID, testAssignee, testCreator, pinnedDueAt(), "follow up", pinnedNow())
	if err != nil {
		t.Fatal(err)
	}
	_ = r.PullEvents()
	if err := r.ReassignAs(newOwner, "", testCreator, "Left the company", "", pinnedNow()); err != nil {
		t.Fatalf("ReassignAs: %v", err)
	}
	ev, ok := r.PullEvents()[0].(reminder.ReassignedEvent)
	if !ok || ev.ReassignedByMembershipID != "" || ev.ActOperatorID != testCreator {
		t.Fatalf("event: %+v, want no member and the operator", ev)
	}
	if err := r.ReassignAs(testAssignee, "", "", "", "", pinnedNow()); !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("nobody: %v, want ErrInvalid", err)
	}
	if err := r.ReassignAs(testAssignee, testCreator, testCreator, "", "", pinnedNow()); !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("both: %v, want ErrInvalid", err)
	}
}
