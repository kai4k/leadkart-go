package query_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
)

// The lead page shows a lead's closed reminders (sent or cancelled) beside the pending ones: newest
// closed first, paged by keyset, never a pending one, never another lead's.
func TestListClosedLeadReminders_NewestClosedFirstAndKeysetPaged(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	pending := seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
	older := seedReminder(t, reminders, assigneeA, pinnedNow().Add(2*time.Hour))
	newer := seedReminder(t, reminders, assigneeB, pinnedNow().Add(3*time.Hour))
	if err := reminders.ByID[older].MarkSent(assigneeA, pinnedNow().Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := reminders.ByID[newer].Cancel(assigneeA, "no longer needed", pinnedNow().Add(5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	h := query.NewListClosedLeadRemindersHandler(reminders)

	first, err := h.Handle(t.Context(), query.ListClosedLeadRemindersQuery{TenantID: testTenantID, LeadID: leadIDA, PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 1 || first.Items[0].ID != newer.String() || !first.HasMore || first.NextCursor == "" {
		t.Fatalf("first page = %+v, want the cancelled reminder, with more", first)
	}
	if first.Items[0].State != "cancelled" || first.Items[0].CancelReason != "no longer needed" {
		t.Errorf("the view must carry how it closed: %+v", first.Items[0])
	}
	cursor, err := pagination.Decode(first.NextCursor, pagination.BindTenant(pagination.ListCrmClosedReminders, testTenantID))
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.Handle(t.Context(), query.ListClosedLeadRemindersQuery{TenantID: testTenantID, LeadID: leadIDA, Cursor: cursor, PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Items) != 1 || second.Items[0].ID != older.String() || second.HasMore {
		t.Fatalf("second page = %+v, want the sent reminder, last", second)
	}
	for _, v := range append(first.Items, second.Items...) {
		if v.ID == pending.String() {
			t.Errorf("a pending reminder is listed as closed: %+v", v)
		}
	}
	if _, err := h.Handle(t.Context(), query.ListClosedLeadRemindersQuery{LeadID: leadIDA}); err == nil {
		t.Error("a missing tenant id must be refused")
	}
}
