//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — reads the projection columns and moves a reminder between leads as the schema owner; the repositories have no read of the projections and no move.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

func projectionOf(t *testing.T, lead string) (last, next *time.Time) {
	t.Helper()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	defer func() { _ = owner.Close(t.Context()) }()
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT last_contacted_at, next_follow_up_at FROM crm.crm_leads WHERE id = $1::uuid`, lead).Scan(&last, &next))
	return last, next
}

func TestLastContacted_KeepsTheLatest(t *testing.T) {
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	proj := adapters.NewLeadProjectionPG(sharedPG.Pool(), f.tx)
	lead := f.lead(t, ctx)
	late, early := f.now.Add(48*time.Hour), f.now.Add(24*time.Hour)

	require.NoError(t, proj.SetLastContacted(ctx, f.tid, lead, late))
	require.NoError(t, proj.SetLastContacted(ctx, f.tid, lead, early), "an older call arriving after a newer one")
	last, _ := projectionOf(t, lead.String())
	require.NotNil(t, last)
	require.True(t, last.Equal(late), "last contacted = %v, want %v", last, late)
}

func TestNextFollowUp_NoPendingIsNull(t *testing.T) {
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	proj := adapters.NewLeadProjectionPG(sharedPG.Pool(), f.tx)
	lead := f.lead(t, ctx)
	require.NoError(t, proj.RecomputeNextFollowUp(ctx, f.tid, lead))
	_, next := projectionOf(t, lead.String())
	require.Nil(t, next)
}

func TestNextFollowUp_RecomputeIgnoresEventOrder(t *testing.T) {
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	proj := adapters.NewLeadProjectionPG(sharedPG.Pool(), f.tx)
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
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	proj := adapters.NewLeadProjectionPG(sharedPG.Pool(), f.tx)
	a, b := f.lead(t, ctx), f.lead(t, ctx)
	r := f.reminder(t, ctx, a, uuid.NewString())
	require.NoError(t, proj.RecomputeNextFollowUp(ctx, f.tid, a))

	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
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
