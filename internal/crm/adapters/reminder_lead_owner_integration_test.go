//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.

package adapters_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// ownerWorld is one company with the repositories and the projection writer over the shared database.
type ownerWorld struct {
	ctx       context.Context
	tid       tenancy.ID
	tx        *pg.Transactor
	leads     *adapters.CrmLeadRepository
	reminders *adapters.ReminderRepository
	project   *adapters.ReminderLeadOwnerPG
	now       time.Time
	actor     string
}

func newOwnerWorld(t *testing.T) *ownerWorld {
	t.Helper()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	tid := tenancy.ID(ids.NewV7().String())
	return &ownerWorld{
		ctx: withTenantCtxFromString(t.Context(), tid.String()), tid: tid, tx: tx,
		leads: adapters.NewCrmLeadRepository(pool, tx), reminders: adapters.NewReminderRepository(pool, tx),
		project: adapters.NewReminderLeadOwnerPG(pool, tx), now: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC), actor: uuid.NewString(),
	}
}

// lead stores a lead owned by owner ("" = the pool).
func (w *ownerWorld) lead(t *testing.T, owner string, n int) crmlead.ID {
	t.Helper()
	l, err := crmlead.New(crmlead.ID(ids.NewV7().String()), w.tid, crmlead.Profile{ContactName: "Lead", PhoneE164: fmt.Sprintf("+9198765%05d", n), City: "Indore", Pincode: "452001"}, w.actor, w.now)
	require.NoError(t, err)
	if owner != "" {
		require.NoError(t, l.Assign(owner, w.actor, "", w.now))
	}
	require.NoError(t, w.leads.Add(w.ctx, l))
	return l.ID()
}

// reassign gives the lead to owner by the aggregate alone: no event has been delivered, so no projection has run.
func (w *ownerWorld) reassign(t *testing.T, lead crmlead.ID, owner string) {
	t.Helper()
	require.NoError(t, w.leads.UpdateByID(w.ctx, w.tid, lead, func(l *crmlead.CrmLead) (bool, error) {
		return true, l.Assign(owner, w.actor, "rebalance", w.now.Add(time.Minute))
	}))
}

// remind stores a pending reminder on the lead, as the creation path does: projected with the owner given.
func (w *ownerWorld) remind(t *testing.T, lead crmlead.ID, projectedOwner string, due time.Time) reminder.ID {
	t.Helper()
	r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), w.tid, lead, w.actor, w.actor, due, "call", w.now)
	require.NoError(t, err)
	r.ProjectLeadOwner(projectedOwner)
	require.NoError(t, w.reminders.Add(w.ctx, r))
	return r.ID()
}

// read lists the scope's follow-ups, walking the cursor to its end (at most 1000 pages), and says how many pages it took.
func (w *ownerWorld) read(t *testing.T, scope []string, pageSize int) (got []reminder.ID, pages int) {
	t.Helper()
	return w.readSorted(t, scope, listquery.Sort{Key: "due", Dir: listquery.Asc}, pageSize)
}

// readSorted is read in the given order.
func (w *ownerWorld) readSorted(t *testing.T, scope []string, sort listquery.Sort, pageSize int) (got []reminder.ID, pages int) {
	t.Helper()
	var cursor pagination.Cursor
	for ; pages < 1000; pages++ {
		page, err := w.reminders.ListFollowUps(w.ctx, w.tid, reminder.FollowUpFilter{LeadScope: scope}, sort, cursor, pageSize)
		require.NoError(t, err)
		for _, r := range page.Items {
			got = append(got, r.ID())
		}
		if !page.HasMore {
			return got, pages + 1
		}
		require.NotEmpty(t, page.NextCursor, "a page that says more carries the cursor")
		cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmFollowUps, w.tid), sort.String(), pagination.ValueTime)
		require.NoError(t, err)
	}
	require.Fail(t, "the cursor never ends")
	return nil, pages
}

// The create path writes the lead's owner on the new reminder (the lead the handler has locked): a scope that names
// the owner reads it, a scope that names another member or the pool does not.
func TestCreateReminder_ProjectsTheLeadOwnerOnTheNewReminder(t *testing.T) {
	t.Parallel()
	w := newOwnerWorld(t)
	ann, bob := uuid.NewString(), uuid.NewString()
	owned, pooled := w.lead(t, ann, 1), w.lead(t, "", 2)
	create := command.NewCreateReminderHandler(w.leads, w.reminders, w.tx, func() time.Time { return w.now }, func() reminder.ID { return reminder.ID(ids.NewV7().String()) })
	mk := func(lead crmlead.ID) reminder.ID {
		out, err := create.Handle(w.ctx, command.CreateReminderCommand{
			TenantID: w.tid, LeadID: lead, AssignedToMembershipID: bob, CreatedByMembershipID: w.actor, Type: reminder.TypeManual, DueAt: w.now.Add(time.Hour),
		})
		require.NoError(t, err)
		return out.ReminderID
	}
	a, p := mk(owned), mk(pooled)
	got, _ := w.read(t, []string{ann}, 50)
	require.Equal(t, []reminder.ID{a}, got, "Ann's lead's reminder: Ann's scope")
	got, _ = w.read(t, []string{bob}, 50)
	require.Empty(t, got, "the reminder is assigned to Bob but its lead is Ann's")
	got, _ = w.read(t, []string{crmlead.UnassignedPool}, 50)
	require.Equal(t, []reminder.ID{p}, got, "the pool's lead's reminder")
}

// The projection writes the lead's owner from the lead, now, whatever event brought it: replayed, repeated or late, the
// same value; only the lead's pending reminders; one lead only.
func TestReminderLeadOwnerProjection_FollowsTheLeadAndIsReplaySafe(t *testing.T) {
	t.Parallel()
	w := newOwnerWorld(t)
	ann, bob := uuid.NewString(), uuid.NewString()
	lead, other := w.lead(t, ann, 1), w.lead(t, ann, 2)
	mine := w.remind(t, lead, ann, w.now.Add(time.Hour))
	theirs := w.remind(t, other, ann, w.now.Add(2*time.Hour))

	w.reassign(t, lead, bob)
	for range 2 { // the event twice
		require.NoError(t, w.project.ProjectLeadOwner(w.ctx, w.tid, lead))
	}
	got, _ := w.read(t, []string{bob}, 50)
	require.Equal(t, []reminder.ID{mine}, got, "after the projection: Bob's")
	got, _ = w.read(t, []string{ann}, 50)
	require.Equal(t, []reminder.ID{theirs}, got, "the other lead's reminder stays Ann's: one lead per message")

	w.reassign(t, lead, ann) // back again, then a LATE delivery of the first event: it reads the lead as it is now
	require.NoError(t, w.project.ProjectLeadOwner(w.ctx, w.tid, lead))
	got, _ = w.read(t, []string{ann}, 50)
	require.ElementsMatch(t, []reminder.ID{mine, theirs}, got)
}

// Visibility never rests on the projection: a lead reassigned away from the rep before the projection has run is not
// shown to the rep, the lead's new owner sees it once the projection has run.
func TestListFollowUps_ALeadReassignedAwayBeforeTheProjectionRanIsNotShown(t *testing.T) {
	t.Parallel()
	w := newOwnerWorld(t)
	rep, bob := uuid.NewString(), uuid.NewString()
	kept, moved := w.lead(t, rep, 1), w.lead(t, rep, 2)
	stays := w.remind(t, kept, rep, w.now.Add(2*time.Hour))
	w.remind(t, moved, rep, w.now.Add(time.Hour))
	w.reassign(t, moved, bob) // no projection yet

	got, _ := w.read(t, []string{rep}, 50)
	require.Equal(t, []reminder.ID{stays}, got, "the moved lead's reminder is still projected to the rep and must not be shown")
	got, _ = w.read(t, []string{bob}, 50)
	require.Empty(t, got, "the projection lags: Bob sees it once it has run")
	require.NoError(t, w.project.ProjectLeadOwner(w.ctx, w.tid, moved))
	got, _ = w.read(t, []string{bob}, 50)
	require.Len(t, got, 1)
}

// A page whose rows the scope check drops is not refilled: it answers short; a page left short still
// carries the next cursor, so walking the cursors ends at every visible reminder and none that was dropped.
func TestListFollowUps_AShortPageStillCarriesTheCursor(t *testing.T) {
	t.Parallel()
	w := newOwnerWorld(t)
	rep, bob := uuid.NewString(), uuid.NewString()
	moved, kept := w.lead(t, rep, 1), w.lead(t, rep, 2)
	for i := range 14 { // fourteen stale rows, due first
		w.remind(t, moved, rep, w.now.Add(time.Duration(i)*time.Minute))
	}
	var want []reminder.ID
	for i := range 3 {
		want = append(want, w.remind(t, kept, rep, w.now.Add(time.Duration(i+1)*time.Hour)))
	}
	w.reassign(t, moved, bob)

	sort := listquery.Sort{Key: "due", Dir: listquery.Asc}
	page, err := w.reminders.ListFollowUps(w.ctx, w.tid, reminder.FollowUpFilter{LeadScope: []string{rep}}, sort, pagination.Cursor{}, 2)
	require.NoError(t, err)
	require.Empty(t, page.Items, "the page of two and its look-ahead row are all stale rows")
	require.True(t, page.HasMore)
	require.NotEmpty(t, page.NextCursor, "a short page still carries the next cursor")

	got, pages := w.read(t, []string{rep}, 2)
	require.Equal(t, want, got, "walking the cursors reaches every visible reminder, in order, none that was dropped")
	require.Greater(t, pages, 2)
}

// A merge moves the loser's reminder to the winner: the winner's owner reads it, without waiting for any event.
func TestReminderLeadOwner_AMergedLeadsReminderIsReadByTheWinnersOwner(t *testing.T) {
	t.Parallel()
	w := newOwnerWorld(t)
	ann, bob := uuid.NewString(), uuid.NewString()
	winner, loser := w.lead(t, bob, 1), w.lead(t, ann, 2)
	moved := w.remind(t, loser, ann, w.now.Add(time.Hour))

	merge := command.NewLeadFollowUps(w.leads, w.reminders, func() time.Time { return w.now })
	require.NoError(t, merge.MoveMerged(w.ctx, w.tid, winner, loser, w.actor))

	got, _ := w.read(t, []string{bob}, 50)
	require.Equal(t, []reminder.ID{moved}, got)
}
