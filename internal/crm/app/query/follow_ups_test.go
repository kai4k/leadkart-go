package query_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/app/query/querytest"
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

func followUps(r *remindertest.FakeRepository) query.ListFollowUpsHandler {
	return querytest.FollowUps(r, pinnedNow(), map[string]leadcontact.Contact{
		string(leadIDA): {Name: "Gupta Medical", PhoneE164: "+919800000001", City: "Indore"},
	})
}

func asc() listquery.Sort { return listquery.Sort{Key: "due", Dir: listquery.Asc} }

func TestListFollowUps_HappyPath(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
	seedReminder(t, reminders, assigneeA, pinnedNow().Add(2*time.Hour))
	seedReminder(t, reminders, assigneeB, pinnedNow().Add(3*time.Hour))
	page, err := followUps(reminders).Handle(t.Context(), query.ListFollowUpsQuery{TenantID: testTenantID, Sort: asc()})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 3 {
		t.Fatalf("items: %d (want 3)", len(page.Items))
	}
}

// Each row names its lead: the worklist shows who to call.
func TestListFollowUps_RowsCarryTheLeadContact(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
	page, err := followUps(reminders).Handle(t.Context(), query.ListFollowUpsQuery{TenantID: testTenantID, Sort: asc()})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("page = %d, %v", len(page.Items), err)
	}
	if v := page.Items[0]; v.LeadName != "Gupta Medical" || v.LeadPhoneE164 != "+919800000001" || v.LeadCity != "Indore" {
		t.Fatalf("lead contact = %q %q %q", v.LeadName, v.LeadPhoneE164, v.LeadCity)
	}
}

// `due` is read on the company's day: overdue is before now, today runs from now to the end of the day,
// upcoming after it.
func TestListFollowUps_BucketsOnTheCompanysDay(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	late := seedReminder(t, reminders, assigneeA, pinnedNow().Add(-time.Hour))
	today := seedReminder(t, reminders, assigneeA, pinnedNow().Add(2*time.Hour)) // 11:00 on 2 June
	next := seedReminder(t, reminders, assigneeA, pinnedNow().Add(20*time.Hour)) // 05:00 on 3 June
	for bucket, want := range map[string]reminder.ID{query.DueOverdue: late, query.DueToday: today, query.DueUpcoming: next} {
		page, err := followUps(reminders).Handle(t.Context(), query.ListFollowUpsQuery{TenantID: testTenantID, Sort: asc(), Due: bucket})
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != want.String() {
			t.Errorf("%s: %d rows, %v; want exactly %s", bucket, len(page.Items), err, want)
		}
	}
}

// `owner` names the member a reminder reminds.
func TestListFollowUps_OwnerIsTheAssignedMember(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
	b := seedReminder(t, reminders, assigneeB, pinnedNow().Add(2*time.Hour))
	page, err := followUps(reminders).Handle(t.Context(), query.ListFollowUpsQuery{
		TenantID: testTenantID, Sort: asc(), Owners: listquery.OwnerQuery{Owners: []string{assigneeB}},
	})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != b.String() {
		t.Fatalf("owner B: %d rows, %v", len(page.Items), err)
	}
}

// ADR 0076 L4 (review G4 final I-4): "my reminders" is the reminders that remind the member plus
// those whose custody projection names them, inside the lead scope the caller already resolved.
func TestListFollowUps_MineIsRemindedPlusStoodInFor(t *testing.T) {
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
	page, err := followUps(reminders).Handle(t.Context(), query.ListFollowUpsQuery{
		TenantID: testTenantID, Sort: asc(), Mine: assigneeA, LeadScope: []string{assigneeA},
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
func TestListFollowUps_LeadScopeIsTheLeadsAssignee(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	reminders.LeadAssignee = func(crmlead.ID) string { return assigneeA }
	seedReminder(t, reminders, assigneeB, pinnedNow().Add(time.Hour)) // reminds B about A's lead
	for name, tc := range map[string]struct {
		scope []string
		want  int
	}{
		"unrestricted":     {nil, 1},
		"the lead's owner": {[]string{assigneeA}, 1},
		"someone else":     {[]string{assigneeB}, 0},
		"an empty scope":   {[]string{}, 0},
	} {
		page, err := followUps(reminders).Handle(t.Context(), query.ListFollowUpsQuery{TenantID: testTenantID, Sort: asc(), LeadScope: tc.scope})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(page.Items) != tc.want {
			t.Errorf("%s: %d reminders, want %d", name, len(page.Items), tc.want)
		}
	}
}

func TestListFollowUps_FilterByType(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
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
	page, err := followUps(reminders).Handle(t.Context(), query.ListFollowUpsQuery{
		TenantID: testTenantID, Sort: asc(), Types: []string{reminder.TypeCallback.String()},
	})
	if err != nil || len(page.Items) != 1 || page.Items[0].Type != reminder.TypeCallback.String() {
		t.Fatalf("callback only: %d rows, %v", len(page.Items), err)
	}
}

func TestListFollowUps_RejectsZeroTenant(t *testing.T) {
	t.Parallel()
	if _, err := followUps(remindertest.NewFakeRepository()).Handle(t.Context(), query.ListFollowUpsQuery{TenantID: tenant.ID(""), Sort: asc()}); err == nil {
		t.Fatal("want input-validation error on zero TenantID")
	}
}

type fakeAssignee map[crmlead.ID]string

func (f fakeAssignee) AssigneeOf(_ context.Context, _ tenant.ID, id crmlead.ID) (string, error) {
	a, ok := f[id]
	if !ok {
		return "", query.ErrLeadNotFound
	}
	return a, nil
}

func TestGetFollowUp_IsTheWorklistRowForOneReminder(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	id := seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
	h := query.NewGetFollowUpHandler(reminders, fakeAssignee{leadIDA: assigneeA}, querytest.Contacts(map[string]leadcontact.Contact{
		string(leadIDA): {Name: "Gupta Medical", PhoneE164: "+919800000001", City: "Indore"},
	}))
	v, err := h.Handle(t.Context(), query.GetFollowUpQuery{TenantID: testTenantID, ReminderID: id})
	if err != nil || v.ID != id.String() || v.LeadName != "Gupta Medical" || v.LeadPhoneE164 != "+919800000001" || v.LeadCity != "Indore" {
		t.Fatalf("row = %+v, %v", v, err)
	}
}

func TestGetFollowUp_OutsideTheCallersScopeIsNotFound(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	id := seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
	h := query.NewGetFollowUpHandler(reminders, fakeAssignee{leadIDA: assigneeA}, querytest.Contacts(nil))
	if _, err := h.Handle(t.Context(), query.GetFollowUpQuery{TenantID: testTenantID, ReminderID: id, OnlyAssignedTo: []string{assigneeB}}); !errors.Is(err, query.ErrFollowUpNotFound) {
		t.Fatalf("a lead outside the scope: %v, want ErrFollowUpNotFound", err)
	}
	if _, err := h.Handle(t.Context(), query.GetFollowUpQuery{TenantID: testTenantID, ReminderID: id, OnlyAssignedTo: []string{assigneeA}}); err != nil {
		t.Fatalf("a lead inside the scope: %v", err)
	}
}

// A `team` with nobody under them is an empty page, never the caller's whole scope (ADR 0089 section 6).
func TestListFollowUps_ATeamOfNobodyIsAnEmptyPage(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	seedReminder(t, reminders, assigneeA, pinnedNow().Add(time.Hour))
	h := querytest.FollowUpsWith(reminders, pinnedNow(), nil, nil, querytest.Team(map[string][]string{assigneeB: {}}))
	page, err := h.Handle(t.Context(), query.ListFollowUpsQuery{TenantID: testTenantID, Sort: asc(), Owners: listquery.OwnerQuery{Team: "01923400-0000-7000-8000-aaaaaaaa00ff"}})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("a team of nobody = %d rows, %v; want an empty page", len(page.Items), err)
	}
}

// A name search looks inside the caller's lead scope: a rep's own three Sharmas are an answer, not "too broad", and
// the refusal never counts leads the caller may not see.
func TestListFollowUps_ASearchCountsOnlyTheScope(t *testing.T) {
	t.Parallel()
	reminders := remindertest.NewFakeRepository()
	names, assignee := map[string]string{}, map[string]string{}
	for i := range query.MaxSearchedLeads + 20 {
		id := ids.NewV7().String()
		names[id], assignee[id] = "Sharma "+id, assigneeB
		if i < 3 {
			assignee[id] = assigneeA
		}
	}
	h := querytest.FollowUpsWith(reminders, pinnedNow(), nil, querytest.Leads{Names: names, Assignee: assignee}, nil)
	if _, err := h.Handle(t.Context(), query.ListFollowUpsQuery{TenantID: testTenantID, Sort: asc(), Name: "sharma", LeadScope: []string{assigneeA}}); err != nil {
		t.Fatalf("a rep with 3 Sharmas: %v, want an answer", err)
	}
	if _, err := h.Handle(t.Context(), query.ListFollowUpsQuery{TenantID: testTenantID, Sort: asc(), Name: "sharma"}); !errors.Is(err, query.ErrSearchTooBroad) {
		t.Fatalf("the unscoped caller: %v, want ErrSearchTooBroad", err)
	}
}
