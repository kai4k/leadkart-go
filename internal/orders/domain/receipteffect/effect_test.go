package receipteffect_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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
