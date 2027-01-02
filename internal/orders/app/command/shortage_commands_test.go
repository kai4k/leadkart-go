package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// shortConfirmed is a confirmed order that Inventory could fill only in part.
func shortConfirmed(t *testing.T) (*ordertest.FakeRepository, command.ApplyShortageChoiceCommand) {
	t.Helper()
	orders, tid, id, actor := confirmedOrder(t)
	o, err := orders.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	request := uuid.NewString()
	require.NoError(t, o.RetryReservation(request, actor, now(), true))
	line := o.ConfirmedPerProduct()[0]
	require.True(t, o.StockShort(request, []order.Shortfall{{ProductID: line.ProductID, RequestedQuantity: line.Quantity, AvailableQuantity: 1}}, nil, now()))
	_ = o.PullEvents()
	return orders, command.ApplyShortageChoiceCommand{TenantID: tid, OrderID: id, By: actor}
}

func newShortageHandler(orders order.Repository, allowed ...string) command.ApplyShortageChoiceHandler {
	policy := quotationtest.Policy{}
	if allowed != nil {
		policy.Set = func(p *commercepolicy.Policy) { p.Fulfilment.ShortageAllowed = allowed }
	}
	return command.NewApplyShortageChoiceHandler(fakeUoW{}, orders, documentnumbertest.NewFakeAllocator(), policy,
		func() order.ID { return order.ID(uuid.NewString()) }, uuid.NewString, now)
}

func reread(t *testing.T, orders order.Repository, tid tenancy.ID, id order.ID) *order.Order {
	t.Helper()
	o, err := orders.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	return o
}

func TestApplyShortageChoice_PartialBackorderSavesTheRestAsItsOwnOrder(t *testing.T) {
	t.Parallel()
	orders, cmd := shortConfirmed(t)
	cmd.Choice = commercepolicy.ShortagePartialBackord

	res, err := newShortageHandler(orders).Handle(t.Context(), cmd)

	require.NoError(t, err)
	child := reread(t, orders, cmd.TenantID, res.BackorderID)
	require.Equal(t, cmd.OrderID, child.BackorderOf())
	require.Equal(t, order.StateConfirmed, child.State())
	require.Equal(t, order.StockAwaiting, reread(t, orders, cmd.TenantID, cmd.OrderID).StockState())
}

func TestApplyShortageChoice_PartialReduceAndRefuse(t *testing.T) {
	t.Parallel()
	orders, cmd := shortConfirmed(t)
	cmd.Choice, cmd.Reason = commercepolicy.ShortagePartialReduce, "batch delayed"
	res, err := newShortageHandler(orders).Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Empty(t, res.BackorderID)
	_, reason, _ := reread(t, orders, cmd.TenantID, cmd.OrderID).Reduction()
	require.Equal(t, "batch delayed", reason)

	orders, cmd = shortConfirmed(t)
	cmd.Choice = commercepolicy.ShortageRefuse
	_, err = newShortageHandler(orders).Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, order.StateTokenPaid, reread(t, orders, cmd.TenantID, cmd.OrderID).State())
}

func TestApplyShortageChoice_RefusesAChoiceTheCompanyDoesNotAllow(t *testing.T) {
	t.Parallel()
	orders, cmd := shortConfirmed(t)
	for _, choice := range []string{commercepolicy.ShortagePartialReduce, commercepolicy.ShortageHold, "nonsense"} {
		cmd.Choice = choice
		_, err := newShortageHandler(orders, commercepolicy.ShortageHold, commercepolicy.ShortageRefuse).Handle(t.Context(), cmd)
		require.ErrorIs(t, err, order.ErrShortageChoiceNotAllowed, choice)
	}
	require.Equal(t, order.StockShort, reread(t, orders, cmd.TenantID, cmd.OrderID).StockState())
}
