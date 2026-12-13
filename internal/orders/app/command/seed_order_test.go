package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// seedOrderAt persists an order walked to the given state (packed, invoiced, dispatching or cancelled).
func seedOrderAt(t *testing.T, repo *ordertest.FakeRepository, tid tenant.ID, actor membership.ID, target order.State) order.ID {
	t.Helper()
	o, err := order.New(order.NewInput{NumberSeq: 1,
		ID: order.ID(uuid.NewString()), TenantID: tid,
		ApprovedQuotationID: quotation.ID(uuid.NewString()), CustomerLeadID: quotation.CustomerLeadID(uuid.NewString()),
		ConfirmedItems: []quotation.LineItem{{
			ProductID: uuid.NewString(), SKU: "SKU-1", Quantity: 10,
			UnitMrpPaise: 10000, UnitSalePaise: 9000, GstRateBps: 500, HSN: "30049099",
		}},
		CreatedByMembershipID: actor, Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within,
	})
	require.NoError(t, err)
	require.NoError(t, o.RecordTokenPayment(actor, now()))
	require.NoError(t, o.Confirm(actor, now()))
	require.NoError(t, o.MarkPacked(actor, now()))
	switch target {
	case order.StateInvoiced, order.StateDispatching, order.StateCancelled:
		require.NoError(t, o.AttachInvoice("inv-1", actor, now()))
	}
	if target == order.StateDispatching {
		require.NoError(t, o.StartDispatch(actor, now()))
	}
	if target == order.StateCancelled {
		require.NoError(t, o.Cancel("changed mind", actor, now()))
	}
	o.PullEvents()
	require.NoError(t, repo.Add(t.Context(), o))
	return o.ID()
}
