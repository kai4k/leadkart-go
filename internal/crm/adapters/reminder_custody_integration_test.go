//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ADR 0076 L4 on a real database: the reminder row carries the stand-in, the custody store lists who
// holds pending reminders across companies and rewrites the stand-in of one assignee's PENDING
// reminders only, in that company only; the assignee never changes.
func TestReminderCustody_StandInIsWrittenOnPendingRowsOfOneAssigneeInOneCompany(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tx := pg.NewTransactor(pool)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	reminders := adapters.NewReminderRepository(pool, tx)
	store := adapters.NewReminderCustodyPG(pool, tx)

	leaver, manager, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)

	seed := func(tid tenant.ID, assignee string) *reminder.Reminder {
		t.Helper()
		l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()), now)
		if err != nil {
			t.Fatal(err)
		}
		if err := leads.Add(withTenantCtxFromString(ctx, tid.String()), l); err != nil {
			t.Fatal(err)
		}
		r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), tid, l.ID(), assignee, assignee, now.Add(time.Hour), "call", now)
		if err != nil {
			t.Fatal(err)
		}
		if err := reminders.Add(withTenantCtxFromString(ctx, tid.String()), r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	read := func(tid tenant.ID, id reminder.ID) *reminder.Reminder {
		t.Helper()
		r, err := reminders.GetByID(withTenantCtxFromString(ctx, tid.String()), tid, id)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	tidA, tidB := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	pendingA, pendingA2 := seed(tidA, leaver), seed(tidA, leaver)
	finishedA := seed(tidA, leaver)
	if err := reminders.UpdateByID(withTenantCtxFromString(ctx, tidA.String()), tidA, finishedA.ID(), func(r *reminder.Reminder) (bool, error) {
		return true, r.Cancel(leaver, "done", now)
	}); err != nil {
		t.Fatal(err)
	}
	othersA := seed(tidA, other)
	sameMemberElsewhere := seed(tidB, leaver) // the same id in another company is another row

	holders, err := store.PendingHolders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, h := range holders {
		if (h.TenantID == tidA && h.Assignee == leaver) || (h.TenantID == tidB && h.Assignee == leaver) || (h.TenantID == tidA && h.Assignee == other) {
			found[h.TenantID.String()+h.Assignee] = true
			if h.Responsible != "" {
				t.Errorf("a fresh reminder has a stand-in: %+v", h)
			}
		}
	}
	if len(found) != 3 {
		t.Fatalf("holders %+v do not list the three (company, assignee) pairs", holders)
	}

	n, err := store.SetResponsible(ctx, tidA, leaver, manager)
	if err != nil || n != 2 {
		t.Fatalf("SetResponsible = %d, %v; want the 2 pending reminders of the leaver in company A", n, err)
	}
	for _, r := range []*reminder.Reminder{pendingA, pendingA2} {
		got := read(tidA, r.ID())
		if got.ResponsibleMembershipID() != manager || got.AssignedToMembershipID() != leaver {
			t.Errorf("pending reminder: responsible %q assignee %q", got.ResponsibleMembershipID(), got.AssignedToMembershipID())
		}
	}
	for name, r := range map[string]struct {
		tid tenant.ID
		rem *reminder.Reminder
	}{"finished": {tidA, finishedA}, "another assignee": {tidA, othersA}, "another company": {tidB, sameMemberElsewhere}} {
		if got := read(r.tid, r.rem.ID()); got.ResponsibleMembershipID() != "" {
			t.Errorf("%s got a stand-in %q", name, got.ResponsibleMembershipID())
		}
	}

	// the stand-in is cleared the same way, and the row then reads back through the repository
	if n, err = store.SetResponsible(ctx, tidA, leaver, ""); err != nil || n != 2 {
		t.Fatalf("clearing = %d, %v", n, err)
	}
	if got := read(tidA, pendingA.ID()); got.ResponsibleMembershipID() != "" {
		t.Errorf("stand-in not cleared: %q", got.ResponsibleMembershipID())
	}
}
