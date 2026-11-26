package query_test

import (
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const (
	testTenantID = tenant.ID("01923400-0000-7000-8000-aaaaaaaa0002")
	leadIDA      = crmlead.ID("01923400-0000-7000-8000-aaaaaaaa0010")
	assigneeA    = "01923400-0000-7000-8000-aaaaaaaa0011"
	assigneeB    = "01923400-0000-7000-8000-aaaaaaaa0012"
)

func pinnedNow() time.Time { return time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC) }

func seedReminder(t *testing.T, r *remindertest.FakeRepository, assignee string, dueAt time.Time) reminder.ID {
	t.Helper()
	id := reminder.ID(ids.NewV7().String())
	rem, err := reminder.NewManualReminder(
		id, testTenantID, leadIDA, assignee, assigneeA,
		dueAt, "", pinnedNow(),
	)
	if err != nil {
		t.Fatalf("seed factory: %v", err)
	}
	if err := r.Add(t.Context(), rem); err != nil {
		t.Fatalf("seed Add: %v", err)
	}
	return id
}

func TestListPendingReminders_HappyPath(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
	seedReminder(t, reminders, assigneeA, pinnedNow().Add(2*time.Hour))
	seedReminder(t, reminders, assigneeB, pinnedNow().Add(3*time.Hour))
	h := query.NewListPendingRemindersHandler(reminders)
	page, err := h.Handle(t.Context(), query.ListPendingRemindersQuery{
		TenantID: testTenantID,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 3 {
		t.Fatalf("items: %d (want 3)", len(page.Items))
	}
}

// ADR 0076 L4 (review G4 final I-4): "my reminders" is the reminders that remind the member plus
// those whose custody projection names them, inside the lead scope the caller already resolved.
func TestListPendingReminders_MineIsRemindedPlusStoodInFor(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	reminders.LeadAssignee = func(crmlead.ID) string { return assigneeA }
	const leaver = "01923400-0000-7000-8000-aaaaaaaa0013"
	own := seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
	standIn := seedReminder(t, reminders, leaver, pinnedNow().Add(2*time.Hour))
	if err := reminders.ByID[standIn].StandInFor(assigneeA); err != nil {
		t.Fatal(err)
	}
	seedReminder(t, reminders, leaver, pinnedNow().Add(3*time.Hour)) // a leaver nobody stands in for yet
	seedReminder(t, reminders, assigneeB, pinnedNow().Add(4*time.Hour))
	page, err := query.NewListPendingRemindersHandler(reminders).Handle(t.Context(), query.ListPendingRemindersQuery{
		TenantID: testTenantID, Mine: assigneeA, SelfFilter: []string{assigneeA},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range page.Items {
		got = append(got, v.ID)
	}
	if len(got) != 2 || !slices.Contains(got, own.String()) || !slices.Contains(got, standIn.String()) {
		t.Fatalf("mine = %v, want exactly the member's own reminder and the one they stand in for", got)
	}
}

// ADR 0076 V6: the scope is the LEAD's assignee; the member a reminder reminds does not matter.
func TestListPendingReminders_SelfFilterIsTheLeadsAssignee(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	reminders.LeadAssignee = func(crmlead.ID) string { return assigneeA } // the lead belongs to A
	seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
	seedReminder(t, reminders, assigneeB, pinnedNow().Add(2*time.Hour)) // reminds B, on A's lead
	h := query.NewListPendingRemindersHandler(reminders)
	for name, tc := range map[string]struct {
		scope []string
		want  int
	}{
		"the lead's owner":            {[]string{assigneeA}, 2},
		"the member a reminder names": {[]string{assigneeB}, 0},
		"the unassigned pool only":    {[]string{crmlead.UnassignedPool}, 0},
		"unrestricted":                {nil, 2},
	} {
		page, err := h.Handle(t.Context(), query.ListPendingRemindersQuery{TenantID: testTenantID, SelfFilter: tc.scope})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(page.Items) != tc.want {
			t.Errorf("%s: %d reminders, want %d", name, len(page.Items), tc.want)
		}
	}
}

func TestListPendingReminders_FilterByType(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
	// seed a callback reminder
	cb, err := reminder.NewCallbackReminder(
		reminder.ID(ids.NewV7().String()), testTenantID, leadIDA, assigneeA, assigneeA,
		"01923400-0000-7000-8000-aaaaaaaa0099",
		pinnedNow().Add(30*time.Minute), "", pinnedNow(),
	)
	if err != nil {
		t.Fatalf("seed callback: %v", err)
	}
	if err := reminders.Add(t.Context(), cb); err != nil {
		t.Fatalf("seed callback Add: %v", err)
	}
	h := query.NewListPendingRemindersHandler(reminders)
	page, err := h.Handle(t.Context(), query.ListPendingRemindersQuery{
		TenantID: testTenantID,
		Filter:   reminder.PendingFilter{Type: reminder.TypeCallback},
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("items: %d (want 1)", len(page.Items))
	}
	if page.Items[0].Type != reminder.TypeCallback.String() {
		t.Fatalf("type: %q", page.Items[0].Type)
	}
}

func TestListPendingReminders_RejectsZeroTenant(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	h := query.NewListPendingRemindersHandler(reminders)
	_, err := h.Handle(t.Context(), query.ListPendingRemindersQuery{
		TenantID: tenant.ID(""),
	})
	if err == nil {
		t.Fatal("want input-validation error on zero TenantID")
	}
}
