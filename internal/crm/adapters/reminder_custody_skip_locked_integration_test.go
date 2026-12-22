//go:build integration

// arch-test:no-synctest — the busy row is a real Postgres row lock held by another connection, which a virtual
// clock cannot advance.
// arch-test:raw-sql-reason — takes a row lock the way an in-flight assignment does, which no repository
// method exposes.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Review G4 final M-7: the custody write is a projection refresh, so it skips a reminder another
// transaction is working on (an assignment moving it) instead of waiting for, or deadlocking with,
// that transaction. The row it skipped is repaired by the next sweep. Without SKIP LOCKED this call
// would block until its context expired.
func TestReminderCustody_SkipsAReminderThatIsBusyInAnotherTransaction(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tx := pg.NewTransactor(pool)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	reminders := adapters.NewReminderRepository(pool, tx)
	store := adapters.NewReminderCustodyPG(pool, tx)

	tid := tenant.ID(ids.NewV7().String())
	tctx := withTenantCtxFromString(ctx, tid.String())
	leaver, manager := uuid.NewString(), uuid.NewString()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()), now)
	require.NoError(t, err)
	require.NoError(t, leads.Add(tctx, l))
	mk := func() *reminder.Reminder {
		r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), tid, l.ID(), leaver, leaver, now.Add(time.Hour), "call", now)
		require.NoError(t, err)
		require.NoError(t, reminders.Add(tctx, r))
		return r
	}
	free, busy := mk(), mk()

	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	lock, err := owner.Begin(ctx)
	require.NoError(t, err)
	_, err = lock.Exec(ctx, `SELECT 1 FROM crm.reminders WHERE id = $1 FOR UPDATE`, busy.ID().String())
	require.NoError(t, err)

	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	n, err := store.SetResponsible(bounded, tid, leaver, manager)
	require.NoError(t, err, "the sweep must not wait for a row another transaction holds")
	require.Equal(t, 1, n, "only the free reminder is written")
	require.NoError(t, lock.Rollback(ctx))

	got := func(r *reminder.Reminder) string {
		x, err := reminders.GetByID(tctx, tid, r.ID())
		require.NoError(t, err)
		return x.ResponsibleMembershipID()
	}
	require.Equal(t, manager, got(free))
	require.Empty(t, got(busy), "the busy reminder keeps its stand-in until the next sweep")

	n, err = store.SetResponsible(ctx, tid, leaver, manager) // the next run catches what was skipped
	require.NoError(t, err)
	require.Equal(t, 2, n, "both pending reminders are written once none is busy")
	require.Equal(t, manager, got(busy))
}
