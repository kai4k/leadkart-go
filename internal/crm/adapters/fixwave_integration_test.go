//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// G4 fix wave on a real database: a reminder move writes its history row in the move's transaction
// (I-3, read back through the keyset), the custody projection is read through its index by the
// ?responsible=me filter (I-4), and the stage-in filter narrows the lead list in SQL (M-5).
func TestFixWave_ReminderMoveTrailCustodyReadAndStageFilter(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tx := pg.NewTransactor(pool)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	reminders := adapters.NewReminderRepository(pool, tx)
	history := adapters.NewReminderAssignmentHistoryPG(pool, tx)

	tid := tenant.ID(ids.NewV7().String())
	tctx := withTenantCtxFromString(ctx, tid.String())
	leaver, heir, manager, actor := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	batch := uuid.NewString()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)

	l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := leads.Add(tctx, l); err != nil {
		t.Fatal(err)
	}
	r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), tid, l.ID(), leaver, leaver, now.Add(time.Hour), "call", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := reminders.Add(tctx, r); err != nil {
		t.Fatal(err)
	}

	// I-4: with the custody projection set, ?responsible=me finds the leaver's reminder for the manager
	if err := reminders.UpdateByID(tctx, tid, r.ID(), func(x *reminder.Reminder) (bool, error) { return true, x.StandInFor(manager) }); err != nil {
		t.Fatal(err)
	}
	page, err := reminders.ListFollowUps(tctx, tid, reminder.FollowUpFilter{Mine: manager}, listquery.Sort{Key: "due", Dir: listquery.Asc}, pagination.Cursor{}, 50)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID() != r.ID() {
		t.Fatalf("the manager's reminders = %d, %v; want the leaver's reminder through the projection", len(page.Items), err)
	}
	if page, err = reminders.ListFollowUps(tctx, tid, reminder.FollowUpFilter{Mine: heir}, listquery.Sort{Key: "due", Dir: listquery.Asc}, pagination.Cursor{}, 50); err != nil || len(page.Items) != 0 {
		t.Fatalf("another member's reminders = %d, %v; want none", len(page.Items), err)
	}

	// I-3: the move leaves a row in the same transaction; the history reads back newest first
	if err := reminders.UpdateByID(tctx, tid, r.ID(), func(x *reminder.Reminder) (bool, error) {
		return true, x.Reassign(heir, actor, "leaver", batch, now.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	got, err := history.ListByLead(tctx, tid, l.ID(), pagination.Cursor{}, 50)
	if err != nil || len(got.Items) != 1 {
		t.Fatalf("reminder moves = %d, %v; want 1", len(got.Items), err)
	}
	row := got.Items[0]
	if row.ReminderID != r.ID() || row.PreviousAssignee != leaver || row.Assignee != heir || row.AssignedBy != actor || row.Reason != "leaver" || row.BatchID != batch {
		t.Fatalf("row %+v", row)
	}
	if after, _ := reminders.GetByID(tctx, tid, r.ID()); after.ResponsibleMembershipID() != "" {
		t.Errorf("the stand-in survived the move: %q", after.ResponsibleMembershipID())
	}

	// M-5: the stage-in filter reaches the SQL: a converted lead is found, an open one is not
	if err := leads.UpdateByID(tctx, tid, l.ID(), func(x *crmlead.CrmLead) (bool, error) { return true, x.Convert(actor, now) }); err != nil {
		t.Fatal(err)
	}
	for stages, want := range map[string][]crmlead.Stage{"converted": {crmlead.StageConverted}, "none": {crmlead.StageNew, crmlead.StageContacted}} {
		p, err := leads.ListPage(tctx, tid, crmlead.ListFilter{Stages: want}, pagination.Cursor{}, 50)
		n := 0
		if err == nil {
			n = len(p.Items)
		}
		wantN := 1
		if stages == "none" {
			wantN = 0
		}
		if err != nil || n != wantN {
			t.Errorf("stages %v: %d leads, %v; want %d", want, n, err, wantN)
		}
	}
}

// A scope that resolves to nobody answers an empty page and runs no statement: the repository here holds no pool
// and no transactor, so any statement (or any transaction) would be a nil dereference.
func TestListFollowUps_ScopeOfNobodyRunsNoStatement(t *testing.T) {
	t.Parallel()
	reminders := adapters.NewReminderRepository(nil, nil)
	tid := tenant.ID(ids.NewV7().String())
	for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
		page, err := reminders.ListFollowUps(withTenantCtxFromString(t.Context(), tid.String()), tid,
			reminder.FollowUpFilter{LeadScope: []string{}}, listquery.Sort{Key: "due", Dir: dir}, pagination.Cursor{}, 50)
		require.NoError(t, err)
		require.Empty(t, page.Items)
		require.False(t, page.HasMore)
	}
}
