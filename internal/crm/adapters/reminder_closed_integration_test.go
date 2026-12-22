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
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// A lead's closed reminders on a real database: sent and cancelled ones only, newest closed first,
// keyset-paged without skipping or repeating a row, and never another company's or lead's.
func TestReminderRepository_ListClosedByLeadPagesNewestClosedFirst(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tx := pg.NewTransactor(pool)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	reminders := adapters.NewReminderRepository(pool, tx)
	tid := tenant.ID(ids.NewV7().String())
	tctx := withTenantCtxFromString(ctx, tid.String())
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	actor := uuid.NewString()

	newLead := func() crmlead.ID {
		l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()), now)
		require.NoError(t, err)
		require.NoError(t, leads.Add(tctx, l))
		return l.ID()
	}
	lead, otherLead := newLead(), newLead()
	mk := func(lead crmlead.ID) reminder.ID {
		r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), tid, lead, actor, actor, now.Add(time.Hour), "call", now)
		require.NoError(t, err)
		require.NoError(t, reminders.Add(tctx, r))
		return r.ID()
	}
	pending, sentFirst, cancelledLast, elsewhere := mk(lead), mk(lead), mk(lead), mk(otherLead)
	update := func(id reminder.ID, fn func(*reminder.Reminder) error) {
		require.NoError(t, reminders.UpdateByID(tctx, tid, id, func(r *reminder.Reminder) (bool, error) { return true, fn(r) }))
	}
	update(sentFirst, func(r *reminder.Reminder) error { return r.MarkSent(actor, now.Add(2*time.Hour)) })
	update(cancelledLast, func(r *reminder.Reminder) error { return r.Cancel(actor, "done", now.Add(3*time.Hour)) })
	update(elsewhere, func(r *reminder.Reminder) error { return r.MarkSent(actor, now.Add(4*time.Hour)) })

	first, err := reminders.ListClosedByLead(tctx, tid, lead, pagination.Cursor{}, 1)
	require.NoError(t, err)
	require.Len(t, first.Items, 1)
	require.Equal(t, cancelledLast, first.Items[0].ID(), "newest closed first")
	require.True(t, first.HasMore)
	cursor, err := pagination.Decode(first.NextCursor, pagination.BindTenant(pagination.ListCrmClosedReminders, tid))
	require.NoError(t, err)
	second, err := reminders.ListClosedByLead(tctx, tid, lead, cursor, 1)
	require.NoError(t, err)
	require.Len(t, second.Items, 1)
	require.Equal(t, sentFirst, second.Items[0].ID())
	require.False(t, second.HasMore, "the pending and the other lead's reminders are not closed rows of this lead (%s, %s)", pending, elsewhere)
}
