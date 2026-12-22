//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — reads the projection columns and moves a reminder between leads as the schema owner; the repositories have no read of the projections and no move.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

func projectionOf(t *testing.T, lead string) (last, next *time.Time) {
	t.Helper()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	defer func() { _ = owner.Close(t.Context()) }()
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT last_contacted_at, next_follow_up_at FROM crm.crm_leads WHERE id = $1::uuid`, lead).Scan(&last, &next))
	return last, next
}

func TestLastContacted_KeepsTheLatest(t *testing.T) {
	t.Parallel()
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	proj := adapters.NewLeadProjectionPG(sharedPG.Pool(t), f.tx)
	lead := f.lead(t, ctx)
	late, early := f.now.Add(48*time.Hour), f.now.Add(24*time.Hour)

	require.NoError(t, proj.SetLastContacted(ctx, f.tid, lead, late))
	require.NoError(t, proj.SetLastContacted(ctx, f.tid, lead, early), "an older call arriving after a newer one")
	last, _ := projectionOf(t, lead.String())
	require.NotNil(t, last)
	require.True(t, last.Equal(late), "last contacted = %v, want %v", last, late)
}

func TestNextFollowUp_NoPendingIsNull(t *testing.T) {
	t.Parallel()
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	proj := adapters.NewLeadProjectionPG(sharedPG.Pool(t), f.tx)
	lead := f.lead(t, ctx)
	require.NoError(t, proj.RecomputeNextFollowUp(ctx, f.tid, lead))
	_, next := projectionOf(t, lead.String())
	require.Nil(t, next)
}

func TestNextFollowUp_RecomputeIgnoresEventOrder(t *testing.T) {
	t.Parallel()
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	proj := adapters.NewLeadProjectionPG(sharedPG.Pool(t), f.tx)
	lead := f.lead(t, ctx)
	assignee := uuid.NewString()
	r1 := f.reminder(t, ctx, lead, assignee) // due now+1h
	require.NoError(t, proj.RecomputeNextFollowUp(ctx, f.tid, lead))
	_, next := projectionOf(t, lead.String())
	require.NotNil(t, next)
	require.True(t, next.Equal(r1.DueAt()))

	// the reminder is done; its created event is replayed afterwards: the recompute reads state, so the
	// done reminder's due time does not come back
	require.NoError(t, f.reminders.UpdateByID(ctx, f.tid, r1.ID(), func(r *reminder.Reminder) (bool, error) {
		return true, r.MarkSent(assignee, f.now)
	}))
	require.NoError(t, proj.RecomputeNextFollowUp(ctx, f.tid, lead))
	require.NoError(t, proj.RecomputeNextFollowUp(ctx, f.tid, lead), "a replay")
	_, next = projectionOf(t, lead.String())
	require.Nil(t, next, "the done reminder's due time must not be resurrected")
}

func TestNextFollowUp_ReminderMovedRecomputesBothLeadsInState(t *testing.T) {
	t.Parallel()
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	proj := adapters.NewLeadProjectionPG(sharedPG.Pool(t), f.tx)
	a, b := f.lead(t, ctx), f.lead(t, ctx)
	r := f.reminder(t, ctx, a, uuid.NewString())
	require.NoError(t, proj.RecomputeNextFollowUp(ctx, f.tid, a))

	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	defer func() { _ = owner.Close(t.Context()) }()
	_, err = owner.Exec(t.Context(), `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(t.Context(), `UPDATE crm.reminders SET lead_id = $1::uuid WHERE id = $2::uuid`, b.String(), r.ID().String())
	require.NoError(t, err)
	require.NoError(t, proj.RecomputeNextFollowUp(ctx, f.tid, a))
	require.NoError(t, proj.RecomputeNextFollowUp(ctx, f.tid, b))

	_, nextA := projectionOf(t, a.String())
	_, nextB := projectionOf(t, b.String())
	require.Nil(t, nextA)
	require.NotNil(t, nextB)
}

// A lost lead has no next follow-up and no due notice, even before its reminders are cancelled: the projection and the
// due scan skip it; and the cancellation the loss starts keeps every reminder, cancelled with its reason, and brings the
// projection to the same place (a converted lead is not touched).
func TestLostLead_HasNoFollowUpAndItsRemindersEnd(t *testing.T) {
	t.Parallel()
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	proj := adapters.NewLeadProjectionPG(sharedPG.Pool(t), f.tx)
	lost, converted := f.lead(t, ctx), f.lead(t, ctx)
	assignee := uuid.NewString()
	// the test's own clock, years before every other test's reminders: the scan lists every company's due reminders in due order under one row limit
	// (500), so the earlier-due rows of other tenants in the same table could fill it before these are read (root cause of the shuffled flake)
	due := time.Date(2002, 3, 4, 5, 6, 7, 0, time.UTC)
	mk := func(lead crmlead.ID) *reminder.Reminder {
		r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), f.tid, lead, assignee, assignee, due, "call", due.Add(-time.Hour))
		require.NoError(t, err)
		require.NoError(t, f.reminders.Add(ctx, r))
		return r
	}
	rLost, rConverted := mk(lost), mk(converted)
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	defer func() { _ = owner.Close(t.Context()) }()
	_, err = owner.Exec(t.Context(), `UPDATE crm.crm_leads SET stage = 'lost', lost_reason = 'x', lost_at = now() WHERE id = $1::uuid`, lost.String())
	require.NoError(t, err)
	_, err = owner.Exec(t.Context(), `UPDATE crm.crm_leads SET stage = 'converted', converted_at = now(), converted_by_membership_id = $2::uuid WHERE id = $1::uuid`, converted.String(), assignee)
	require.NoError(t, err)

	require.NoError(t, proj.RecomputeNextFollowUp(ctx, f.tid, lost))
	require.NoError(t, proj.RecomputeNextFollowUp(ctx, f.tid, converted))
	_, nextLost := projectionOf(t, lost.String())
	_, nextConverted := projectionOf(t, converted.String())
	require.Nil(t, nextLost, "a lost lead has no next follow-up")
	require.NotNil(t, nextConverted, "a converted lead keeps its follow-ups: a customer is called again")

	listed, err := adapters.NewReminderDueScannerPG(sharedPG.Pool(t), f.tx).DueReminders(t.Context(), due.Add(time.Minute), jobs.ReminderDueScanLimit)
	require.NoError(t, err)
	var ours []reminder.ID
	for _, c := range listed {
		if c.TenantID == f.tid {
			ours = append(ours, c.ReminderID)
		}
	}
	require.Equal(t, []reminder.ID{rConverted.ID()}, ours, "the scan never lists a lost lead's reminder")

	n, err := command.NewCancelLostLeadRemindersHandler(f.reminders, time.Now).Handle(ctx, command.CancelLostLeadRemindersCommand{TenantID: f.tid, LeadID: lost, By: assignee})
	require.NoError(t, err)
	require.Equal(t, 1, n)
	got, err := f.reminders.GetByID(ctx, f.tid, rLost.ID())
	require.NoError(t, err)
	require.Equal(t, reminder.StateCancelled, got.State(), "kept, cancelled with its reason, never deleted")
	require.Equal(t, command.LostLeadReminderReason, got.CancelReason())
}
