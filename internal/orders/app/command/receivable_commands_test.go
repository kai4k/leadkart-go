package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

type fakeLedger struct {
	issuedAt, dueOn time.Time
	missing         bool
	changes         []command.DueDateChange
	reminders       []command.ReminderEntry
}

func (f *fakeLedger) DueDateOf(context.Context, tenant.ID, string) (time.Time, time.Time, error) {
	if f.missing {
		return time.Time{}, time.Time{}, receivable.ErrNotFound
	}
	return f.issuedAt, f.dueOn, nil
}

func (f *fakeLedger) ExtendDueDate(_ context.Context, c command.DueDateChange) error {
	f.changes = append(f.changes, c)
	f.dueOn = c.To
	return nil
}

func (f *fakeLedger) AddReminder(_ context.Context, r command.ReminderEntry) error {
	f.reminders = append(f.reminders, r)
	return nil
}

func ledgerNow() time.Time { return time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC) }

func TestChangeDueDate(t *testing.T) {
	t.Parallel()
	tid, actor := tenant.ID("t1"), membership.ID("m1")
	newLedger := func() *fakeLedger {
		return &fakeLedger{issuedAt: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC), dueOn: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}
	}
	h := func(l *fakeLedger) command.ChangeDueDateHandler {
		return command.NewChangeDueDateHandler(fakeUoW{}, l, terms30(), ledgerNow, func() string { return "chg-1" })
	}

	t.Run("an extension is written with its history", func(t *testing.T) {
		t.Parallel()
		l := newLedger()
		err := h(l).Handle(t.Context(), command.ChangeDueDateCommand{TenantID: tid, InvoiceID: "i1", DueOn: time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC), Reason: " customer asked ", By: actor})
		require.NoError(t, err)
		require.Len(t, l.changes, 1)
		require.Equal(t, "customer asked", l.changes[0].Reason)
		require.Equal(t, time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), l.changes[0].From)
		require.Equal(t, ledgerNow(), l.changes[0].At)
	})
	t.Run("a date before the invoice is refused and nothing is written", func(t *testing.T) {
		t.Parallel()
		l := newLedger()
		err := h(l).Handle(t.Context(), command.ChangeDueDateCommand{TenantID: tid, InvoiceID: "i1", DueOn: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), Reason: "x", By: actor})
		require.ErrorIs(t, err, receivable.ErrInvalid)
		require.Empty(t, l.changes)
	})
	t.Run("a missing reason is refused", func(t *testing.T) {
		t.Parallel()
		l := newLedger()
		err := h(l).Handle(t.Context(), command.ChangeDueDateCommand{TenantID: tid, InvoiceID: "i1", DueOn: time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC), By: actor})
		require.ErrorIs(t, err, receivable.ErrInvalid)
	})
	t.Run("an unknown invoice is not found", func(t *testing.T) {
		t.Parallel()
		l := newLedger()
		l.missing = true
		err := h(l).Handle(t.Context(), command.ChangeDueDateCommand{TenantID: tid, InvoiceID: "nope", DueOn: time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC), Reason: "x", By: actor})
		require.ErrorIs(t, err, receivable.ErrNotFound)
	})
}

func TestLogReminder(t *testing.T) {
	t.Parallel()
	l := &fakeLedger{}
	h := command.NewLogReminderHandler(fakeUoW{}, l, ledgerNow, func() string { return "rem-1" })

	id, err := h.Handle(t.Context(), command.LogReminderCommand{TenantID: "t1", InvoiceID: "i1", Channel: receivable.ChannelWhatsApp, Note: " sent ", By: "m1"})
	require.NoError(t, err)
	require.Equal(t, "rem-1", id)
	require.Equal(t, "sent", l.reminders[0].Note)

	_, err = h.Handle(t.Context(), command.LogReminderCommand{TenantID: "t1", InvoiceID: "i1", Channel: "pigeon", By: "m1"})
	require.ErrorIs(t, err, receivable.ErrInvalid)
	require.Len(t, l.reminders, 1)
}
