package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

type recordingAllocations struct {
	calls []string
	rows  []command.BatchAllocation
	err   error
}

func (a *recordingAllocations) ReplaceCurrent(
	_ context.Context, _ tenant.ID, _, requestID string, rows []command.BatchAllocation, _ membership.ID, _ time.Time,
) error {
	a.calls, a.rows = append(a.calls, requestID), rows
	return a.err
}

// askedOrder is a confirmed order awaiting Inventory's answer, with the request id it waits for.
func askedOrder(t *testing.T) (*reopenRig, string) {
	t.Helper()
	r := newReopenRig(t)
	require.NoError(t, r.confirm(t))
	return r, stored(t, r).ReservationRequestID()
}

func stored(t *testing.T, r *reopenRig) *order.Order {
	t.Helper()
	o, err := r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.NoError(t, err)
	return o
}

func heldCommand(r *reopenRig, requestID string) command.StockReservedCommand {
	return command.StockReservedCommand{TenantID: r.tid, OrderID: r.orderID, RequestID: requestID,
		Allocations: []command.BatchAllocation{{ProductID: uuid.NewString(), BatchID: uuid.NewString(), BatchNumber: "B1",
			ExpiryMonth: "2027-05", MRPPaise: 100_000, Quantity: 1}}}
}

func TestStockAnswers_HeldAndAllocationsCommitTogether(t *testing.T) {
	t.Parallel()
	r, requestID := askedOrder(t)
	writer := &recordingAllocations{err: errors.New("boom")}
	h := command.NewStockReservedHandler(fakeUoW{}, r.orders, writer, now)

	require.ErrorContains(t, h.Handle(t.Context(), heldCommand(r, requestID)), "boom",
		"a failed allocation write fails the whole answer, so the transaction rolls back")

	r2, requestID2 := askedOrder(t)
	writer = &recordingAllocations{}
	h = command.NewStockReservedHandler(fakeUoW{}, r2.orders, writer, now)
	require.NoError(t, h.Handle(t.Context(), heldCommand(r2, requestID2)))
	require.Equal(t, order.StockHeld, stored(t, r2).StockState())
	require.Equal(t, []string{requestID2}, writer.calls)
	require.Len(t, writer.rows, 1)
}

func TestStockAnswers_StaleRequestIsIgnored(t *testing.T) {
	t.Parallel()
	r, _ := askedOrder(t)
	writer := &recordingAllocations{}
	h := command.NewStockReservedHandler(fakeUoW{}, r.orders, writer, now)

	require.NoError(t, h.Handle(t.Context(), heldCommand(r, uuid.NewString())))
	require.NoError(t, command.NewStockShortHandler(r.orders, now).Handle(t.Context(), command.StockShortCommand{TenantID: r.tid, OrderID: r.orderID, RequestID: uuid.NewString(),
		Shortfalls: []order.Shortfall{{ProductID: uuid.NewString(), RequestedQuantity: 1}}}))

	require.Equal(t, order.StockAwaiting, stored(t, r).StockState())
	require.Empty(t, writer.calls)
}

func TestStockAnswers_HandledTwiceActsOnce(t *testing.T) {
	t.Parallel()
	r, requestID := askedOrder(t)
	writer := &recordingAllocations{}
	h := command.NewStockReservedHandler(fakeUoW{}, r.orders, writer, now)

	require.NoError(t, h.Handle(t.Context(), heldCommand(r, requestID)))
	require.NoError(t, h.Handle(t.Context(), heldCommand(r, requestID)))
	require.Len(t, writer.calls, 1)

	short, shortID := askedOrder(t)
	hs := command.NewStockShortHandler(short.orders, now)
	cmd := command.StockShortCommand{TenantID: short.tid, OrderID: short.orderID, RequestID: shortID,
		Shortfalls: []order.Shortfall{{ProductID: uuid.NewString(), RequestedQuantity: 1}}}
	require.NoError(t, hs.Handle(t.Context(), cmd))
	require.NoError(t, hs.Handle(t.Context(), cmd))
	require.Equal(t, order.StockShort, stored(t, short).StockState())
	require.Equal(t, cmd.Shortfalls, stored(t, short).StockShortfalls())
}
