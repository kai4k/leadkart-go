package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// seedInvoicedOrder persists an invoiced order (the state a dispatch starts from).
func seedInvoicedOrder(t *testing.T, repo *ordertest.FakeRepository, tid tenant.ID, actor membership.ID) order.ID {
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
	require.NoError(t, o.RecordToken(receiptToken(), actor, now()))
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: now(), ReservationRequestID: uuid.NewString()}))
	require.NoError(t, ordertest.Pack(o, actor, now()))
	require.NoError(t, o.AttachInvoice("inv-1", actor, now()))
	o.PullEvents()
	require.NoError(t, repo.Add(t.Context(), o))
	return o.ID()
}

// receiptToken is a token ref of a receipt (the token saga's): the order takes it as its token. Money received by hand
// is a receipt since the hand token route retired (plan 2 Task 13).
func receiptToken() order.TokenRef {
	return order.TokenRef{Kind: order.TokenReceipt, ID: uuid.NewString()}
}

// takeToken moves the stored order quotation_approved → token_paid by a receipt's token, as the token saga does.
func takeToken(t *testing.T, repo order.Repository, tid tenant.ID, id order.ID, actor membership.ID) {
	t.Helper()
	require.NoError(t, repo.UpdateByID(t.Context(), tid, id, func(o *order.Order) (bool, error) {
		return true, o.RecordToken(receiptToken(), actor, now())
	}))
}

// heldToken records a receipt of amount for the stored order, held as its token, and moves the order to token_paid by
// it, as the token saga does: the receipt is the order's token money.
func heldToken(t *testing.T, orders order.Repository, receipts receipt.Repository, tid tenant.ID, id order.ID, actor membership.ID, amount int64) {
	t.Helper()
	o, err := orders.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	r, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: tid, NumberSeq: 1, CustomerLeadID: o.CustomerLeadID().String(),
		AmountPaise: amount, Method: payment.MethodUPI, ReceivedOn: now().Truncate(24 * time.Hour), OrderID: id.String(), By: actor, Now: now()})
	require.NoError(t, err)
	r.HoldEarmark(now())
	require.NoError(t, receipts.Add(t.Context(), r))
	require.NoError(t, orders.UpdateByID(t.Context(), tid, id, func(o *order.Order) (bool, error) {
		return true, o.RecordToken(order.TokenRef{Kind: order.TokenReceipt, ID: r.ID().String()}, actor, now())
	}))
}
