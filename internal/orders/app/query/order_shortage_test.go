package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

type backordersFake map[order.ID][]query.OrderRefView

func (f backordersFake) BackordersOf(_ context.Context, _ tenancy.ID, id order.ID) ([]query.OrderRefView, error) {
	return f[id], nil
}

// A short order reads with what may be done with it, and each half of a split names the other.
func TestGetOrderHandler_ShortOrderOffersItsChoicesAndLinksItsBackorder(t *testing.T) {
	t.Parallel()
	lead := "0190a000-0000-7000-8000-0000000000a1"
	repo, id := ordertest.NewFakeRepository(), order.ID("0190a000-0000-7000-8000-0000000000e1")
	items := scopeItems()
	items[0].Quantity = 10
	confirmable, err := order.New(order.NewInput{
		NumberSeq: 1042, ID: id, TenantID: scopeTenant,
		ApprovedQuotationID: "0190a000-0000-7000-8000-0000000000d1", CustomerLeadID: quotation.CustomerLeadID(lead),
		ConfirmedItems: items, CreatedByMembershipID: scopeMe, Now: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within,
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), confirmable))
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	actor := memberid.ID(scopeMe)
	require.NoError(t, repo.UpdateByID(t.Context(), scopeTenant, id, func(o *order.Order) (bool, error) {
		request := ids.NewV7().String()
		if err := o.Confirm(order.ConfirmInput{Actor: actor, Now: now, ReservationRequestID: request}); err != nil {
			return false, err
		}
		line := o.ConfirmedPerProduct()[0]
		require.True(t, o.StockShort(request, []order.Shortfall{{ProductID: line.ProductID, RequestedQuantity: line.Quantity, AvailableQuantity: 1}}, nil, now))
		return true, nil
	}))
	read := func(repo *ordertest.FakeRepository, id order.ID, backorders backordersFake) *query.OrderView {
		h := query.NewGetOrderHandler(repo, &leadsFake{}, query.WithPolicy(quotationtest.Policy{}), query.WithBackorders(backorders))
		v, err := h.Handle(t.Context(), query.GetOrderQuery{TenantID: scopeTenant, OrderID: id, Scope: scopeOf(t, leadscope.Input{MembershipID: scopeMe, All: true})})
		require.NoError(t, err)
		return v
	}

	v := read(repo, id, nil)
	require.Equal(t, &query.ShortageView{Choices: []string{"refuse", "partial_backorder", "partial_reduce"}}, v.Shortage)
	require.Nil(t, v.BackorderOf)
	require.Empty(t, v.Backorders)

	short, err := repo.GetByID(t.Context(), scopeTenant, id)
	require.NoError(t, err)
	child, err := short.ShipAvailable(order.ID(ids.NewV7().String()), 1043, order.CutInput{Actor: actor, Now: now, ReservationRequestID: ids.NewV7().String(), TaxRule: gsttax.Sales{}})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), child))

	v = read(repo, child.ID(), nil)
	require.Equal(t, []string{"partial_backorder", "partial_reduce"}, v.Shortage.Choices, "a backorder cannot be sent back to quotation")
	require.Equal(t, &query.OrderRefView{ID: id.String(), NumberDisplay: "SO-1042"}, v.BackorderOf)

	ref := query.OrderRefView{ID: child.ID().String(), NumberDisplay: "SO-1043"}
	v = read(repo, id, backordersFake{id: {ref}})
	require.Equal(t, []query.OrderRefView{ref}, v.Backorders)
}
