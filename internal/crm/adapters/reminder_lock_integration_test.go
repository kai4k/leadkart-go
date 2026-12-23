//go:build integration

// arch-test:no-synctest — the second writer blocks on a real Postgres row lock across the wire
// protocol, which a virtual clock cannot advance.
// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

type reminderLockFixture struct {
	leads     *adapters.CrmLeadRepository
	reminders *adapters.ReminderRepository
	tx        *pg.Transactor
	tid       tenancy.ID
	now       time.Time
}

func newReminderLockFixture(t *testing.T) reminderLockFixture {
	t.Helper()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	return reminderLockFixture{
		leads: adapters.NewCrmLeadRepository(pool, tx), reminders: adapters.NewReminderRepository(pool, tx), tx: tx,
		tid: tenancy.ID(ids.NewV7().String()), now: time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC),
	}
}

func (f reminderLockFixture) lead(t *testing.T, ctx context.Context) crmlead.ID {
	t.Helper()
	l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), f.tid, newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()), f.now)
	require.NoError(t, err)
	require.NoError(t, f.leads.Add(ctx, l))
	return l.ID()
}

func (f reminderLockFixture) reminder(t *testing.T, ctx context.Context, lead crmlead.ID, assignee string) *reminder.Reminder {
	t.Helper()
	r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), f.tid, lead, assignee, assignee, f.now.Add(time.Hour), "call", f.now)
	require.NoError(t, err)
	require.NoError(t, f.reminders.Add(ctx, r))
	return r
}

// Review G4 lifecycle I-1: ListPagePending joins the transaction of its caller. Inside the
// assignment's transaction the reminders it has just written are visible to it (a list on a second
// connection saw only committed state, so the move looped on the same page and held two pool
// connections), and paging with the returned cursor covers every row of more than one page.
func TestReminderRepository_ListPagePendingJoinsTheAmbientTransaction(t *testing.T) {
	t.Parallel()
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	assignee := uuid.NewString()
	const total = pagination.MaxPageSize + 25

	err := f.tx.WithinTenantTx(ctx, tenancy.ID(f.tid), func(ctx context.Context) error {
		lead := f.lead(t, ctx)
		for range total {
			f.reminder(t, ctx, lead, assignee)
		}
		seen := map[reminder.ID]bool{}
		var cursor pagination.Cursor
		for pages := 0; ; pages++ {
			require.Less(t, pages, 5, "paging did not terminate")
			page, err := f.reminders.ListPagePending(ctx, f.tid, reminder.PendingFilter{LeadID: lead, AssigneeMembershipID: assignee}, cursor, pagination.MaxPageSize)
			require.NoError(t, err)
			for _, r := range page.Items {
				seen[r.ID()] = true
			}
			if !page.HasMore {
				break
			}
			cursor, err = pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListCrmPendingReminders, f.tid))
			require.NoError(t, err)
		}
		require.Len(t, seen, total, "the in-transaction list must see this transaction's own rows")
		return nil
	})
	require.NoError(t, err)
}

// Review G4 lifecycle I-2: UpdateByID loads the reminder FOR UPDATE. A lead reassignment that moves
// a reminder while its assignee marks it sent cannot resurrect it: the second writer waits for the
// first, then sees the sent reminder and is refused.
func TestReminderRepository_UpdateByIDLocksTheRow(t *testing.T) {
	t.Parallel()
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	assignee, heir := uuid.NewString(), uuid.NewString()
	rem := f.reminder(t, ctx, f.lead(t, ctx), assignee)

	// The first writer joins a transaction the test can name (its backend pid), so the lock proof is
	// about this holder and no other writer of the same statement.
	firstIn, release := make(chan struct{}), make(chan struct{})
	holder := make(chan uint32, 1)
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- f.tx.WithinTenantTx(ctx, tenancy.ID(f.tid), func(ctx context.Context) error {
			tx, _ := pg.TxFromContext(ctx)
			holder <- tx.Conn().PgConn().PID()
			return f.reminders.UpdateByID(ctx, f.tid, rem.ID(), func(r *reminder.Reminder) (bool, error) {
				close(firstIn)
				select { // hold the transaction open; a test that dies first cancels ctx, which rolls it back
				case <-release:
				case <-ctx.Done():
					return false, ctx.Err()
				}
				return true, r.MarkSent(assignee, f.now)
			})
		})
	}()
	<-firstIn
	secondRead := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- f.reminders.UpdateByID(ctx, f.tid, rem.ID(), func(r *reminder.Reminder) (bool, error) {
			close(secondRead)
			return true, r.Reassign(heir, assignee, "test", "", f.now)
		})
	}()
	// Deterministic, no timing window: either the second writer reads the row (no lock: fail at once) or
	// Postgres shows its load statement queued on the first writer's lock.
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%crm.reminders%FOR UPDATE%", <-holder, secondRead); err != nil {
		close(release)
		t.Fatalf("the second writer must queue behind the first's row lock (UpdateByID locks the row): %v", err)
	}
	close(release)
	require.NoError(t, <-firstDone)
	require.True(t, errors.Is(<-secondDone, reminder.ErrConflict))

	got, err := f.reminders.GetByID(ctx, f.tid, rem.ID())
	require.NoError(t, err)
	require.Equal(t, reminder.StateSent, got.State(), "a sent reminder must not be resurrected")
	require.Equal(t, assignee, got.AssignedToMembershipID())
}
