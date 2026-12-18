package receipteffect_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect/receipteffecttest"
)

// The order's step of a receipt cancel is recorded once (ADR 0086): applied with no reason, or failed with why
// (order_moved_on, money_changed) and the order's state then; anything else is refused at construction. The store
// keeps one outcome per receipt.
func TestEffect_OnePerReceipt(t *testing.T) {
	t.Parallel()
	in := receipteffect.NewInput{TenantID: tenant.ID(uuid.NewString()), ReceiptID: receipteffect.ID(uuid.NewString()), OrderID: uuid.NewString(),
		Status: receipteffect.Failed, Reason: receipteffect.ReasonOrderMovedOn, OrderState: order.StateInvoiced,
		By: membership.ID(uuid.NewString()), At: time.Date(2026, 6, 1, 12, 0, 0, 123456789, time.UTC)}
	failed, err := receipteffect.New(in)
	require.NoError(t, err)
	require.Equal(t, receipteffect.Failed, failed.Status())
	require.Equal(t, receipteffect.ReasonOrderMovedOn, failed.Reason())
	require.Equal(t, order.StateInvoiced, failed.OrderState())
	require.Equal(t, time.Date(2026, 6, 1, 12, 0, 0, 123456000, time.UTC), failed.OccurredAt(), "kept to the microsecond, as stored")

	for name, mutate := range map[string]func(*receipteffect.NewInput){
		"an unknown reason":          func(x *receipteffect.NewInput) { x.Reason = "bank_down" },
		"a failure with no reason":   func(x *receipteffect.NewInput) { x.Reason = "" },
		"an applied one with reason": func(x *receipteffect.NewInput) { x.Status = receipteffect.Applied },
		"an unknown status":          func(x *receipteffect.NewInput) { x.Status = "pending" },
		"an unknown order state":     func(x *receipteffect.NewInput) { x.OrderState = "lost" },
		"no order":                   func(x *receipteffect.NewInput) { x.OrderID = "" },
		"no member":                  func(x *receipteffect.NewInput) { x.By = "" },
		"no time":                    func(x *receipteffect.NewInput) { x.At = time.Time{} },
	} {
		bad := in
		mutate(&bad)
		_, err := receipteffect.New(bad)
		require.ErrorIs(t, err, receipteffect.ErrInvalid, name)
	}

	store := receipteffecttest.NewFakeRepository()
	require.NoError(t, store.Add(t.Context(), failed))
	app := in
	app.Status, app.Reason, app.OrderState = receipteffect.Applied, "", order.StateCancelled
	applied, err := receipteffect.New(app)
	require.NoError(t, err)
	require.ErrorIs(t, store.Add(t.Context(), applied), receipteffect.ErrAlreadyRecorded)
	got, err := store.GetByID(t.Context(), in.TenantID, in.ReceiptID)
	require.NoError(t, err)
	require.Equal(t, receipteffect.Failed, got.Status())
	_, err = store.GetByID(t.Context(), in.TenantID, receipteffect.ID(uuid.NewString()))
	require.ErrorIs(t, err, receipteffect.ErrNotFound)
}

// AC3b B: a failed notice is dismissed by a person who saw it, with a reason of 10 to 500 characters and who dismissed it
// (the member, or LeadKart's operator person: exactly one). The failed row stays; an applied step, or one already
// dismissed, has no notice to dismiss.
func TestDismiss(t *testing.T) {
	t.Parallel()
	in := receipteffect.NewInput{TenantID: tenant.ID(uuid.NewString()), ReceiptID: receipteffect.ID(uuid.NewString()), OrderID: uuid.NewString(),
		Status: receipteffect.Failed, Reason: receipteffect.ReasonMoneyChanged, OrderState: order.StateConfirmed,
		By: membership.ID(uuid.NewString()), At: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	failed, err := receipteffect.New(in)
	require.NoError(t, err)
	at := time.Date(2026, 6, 2, 9, 30, 0, 123456789, time.UTC)
	member := creditapplication.Author{MembershipID: membership.ID(uuid.NewString())}
	person := creditapplication.Author{OperatorPersonID: uuid.NewString()}

	d, err := receipteffect.Dismiss(failed, receipteffect.DismissInput{By: member, Reason: "  The order was fixed by hand.  ", At: at})
	require.NoError(t, err)
	require.Equal(t, "The order was fixed by hand.", d.Reason())
	require.Equal(t, member, d.By())
	require.Equal(t, in.ReceiptID, d.ReceiptID())
	require.Equal(t, in.TenantID, d.TenantID())
	require.Equal(t, at.Truncate(time.Microsecond), d.At(), "kept to the microsecond, as stored")
	_, err = receipteffect.Dismiss(failed, receipteffect.DismissInput{By: person, Reason: "Staff fixed the order by hand.", At: at})
	require.NoError(t, err, "LeadKart's operator person may dismiss")

	for name, bad := range map[string]receipteffect.DismissInput{
		"no reason":         {By: member, Reason: "", At: at},
		"too short":         {By: member, Reason: "too short", At: at},
		"short once padded": {By: member, Reason: "   short    ", At: at},
		"too long":          {By: member, Reason: strings.Repeat("x", 501), At: at},
		"no author":         {Reason: "A good enough reason.", At: at},
		"two authors":       {By: creditapplication.Author{MembershipID: member.MembershipID, OperatorPersonID: person.OperatorPersonID}, Reason: "A good enough reason.", At: at},
		"no time":           {By: member, Reason: "A good enough reason."},
	} {
		_, err := receipteffect.Dismiss(failed, bad)
		require.ErrorIs(t, err, receipteffect.ErrInvalid, name)
	}
	_, err = receipteffect.Dismiss(failed, receipteffect.DismissInput{By: member, Reason: strings.Repeat("ऑ", 500), At: at})
	require.NoError(t, err, "500 characters, counted as characters, not bytes")

	applied := in
	applied.Status, applied.Reason = receipteffect.Applied, ""
	ok, err := receipteffect.New(applied)
	require.NoError(t, err)
	_, err = receipteffect.Dismiss(ok, receipteffect.DismissInput{By: member, Reason: "A good enough reason.", At: at})
	require.ErrorIs(t, err, receipteffect.ErrNothingToDismiss, "an applied step has no notice")

	again := receipteffect.UnmarshalFromDB(receipteffect.Snapshot{ReceiptID: in.ReceiptID, TenantID: in.TenantID, OrderID: in.OrderID,
		Status: receipteffect.Failed, Reason: receipteffect.ReasonMoneyChanged, OrderState: order.StateConfirmed, OccurredAt: in.At, By: in.By, Dismissal: &d})
	_, err = receipteffect.Dismiss(again, receipteffect.DismissInput{By: member, Reason: "A good enough reason.", At: at})
	require.ErrorIs(t, err, receipteffect.ErrNothingToDismiss, "already dismissed")
	require.Equal(t, &d, again.Dismissal())
}
