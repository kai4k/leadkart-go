package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

func newAmendHandler(orders order.Repository) command.AmendOrderHandler {
	policy := quotationtest.Policy{Set: func(p *commercepolicy.Policy) {
		p.Pricing.DiscountEnabled, p.Pricing.DiscountMaxBps = true, 2000
		p.Approvals.DiscountLimitBps = commercepolicy.TierLimits{Default: 500}
	}}
	return command.NewAmendOrderHandler(fakeUoW{}, orders, quotationtest.NewFakeCatalog(), policy, nil, nil, uuid.NewString, now)
}

func TestAmendOrder_RepricesTheNewLinesAndReopensAConfirmedOrder(t *testing.T) {
	t.Parallel()
	orders, tid, id, actor := confirmedOrder(t)
	item := sampleItem()
	item.Quantity = 40

	err := newAmendHandler(orders).Handle(t.Context(), command.AmendOrderCommand{
		TenantID: tid, OrderID: id, Items: []command.QuotationLine{item}, By: actor,
	})

	require.NoError(t, err)
	o := reread(t, orders, tid, id)
	require.Equal(t, order.StateTokenPaid, o.State())
	require.Equal(t, int32(40), o.ConfirmedItems()[0].Quantity)
}

func TestAmendOrder_RefusesADiscountAboveTheCallersLimit(t *testing.T) {
	t.Parallel()
	orders, tid, id, actor := confirmedOrder(t)
	item := sampleItem()
	item.DiscountBps = 1000

	err := newAmendHandler(orders).Handle(t.Context(), command.AmendOrderCommand{
		TenantID: tid, OrderID: id, Items: []command.QuotationLine{item}, By: actor,
	})

	require.ErrorIs(t, err, quotation.ErrDiscountApprovalRequired)
	require.Equal(t, order.StateConfirmed, reread(t, orders, tid, id).State())
}
