package subscribers_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// The subscriber hands the event's fields to the order: a paid line moves a waiting order to token_paid with the
// payment as its ref, the returned line gives it back. A malformed event, or an order that does not exist, can never
// succeed: dead-lettered, not retried.
func TestChequeTokenSubscriber_TakesAndReturnsTheToken(t *testing.T) {
	t.Parallel()
	orders := ordertest.NewFakeRepository()
	tid, actor := uuid.New(), uuid.NewString()
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: order.ID(uuid.NewString()), TenantID: tenant.ID(tid.String()),
		ApprovedQuotationID: quotation.ID(uuid.NewString()), CustomerLeadID: quotation.CustomerLeadID(uuid.NewString()),
		ConfirmedItems:        []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1, UnitMrpPaise: 100, UnitSalePaise: 100}},
		CreatedByMembershipID: membership.ID(actor), Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, orders.Add(t.Context(), o))
	payments := paymenttest.NewFakeRepository()
	s := subscribers.NewChequeTokenSubscriber(
		command.NewTakeChequeTokenHandler(fakeUoW{}, orders, payments, now),
		command.NewReturnChequeTokenHandler(fakeUoW{}, orders, payments, now))

	paid := &integrationevents.OrderPaidByChequeV1{TenantIDClaim: tid, OrderID: o.ID().String(), PaymentID: uuid.NewString(),
		ChequeID: uuid.NewString(), Presentation: 1, AmountPaise: 25000, ByMembershipID: actor, PaidAtUTC: now()}
	require.NoError(t, s.HandleTake(t.Context(), paid))
	got, _ := orders.GetByID(t.Context(), tenant.ID(tid.String()), o.ID())
	require.Equal(t, order.StateTokenPaid, got.State())
	ref, _ := got.TokenRef()
	require.Equal(t, order.TokenRef{Kind: order.TokenChequePayment, ID: paid.PaymentID}, ref)

	require.NoError(t, s.HandleReturn(t.Context(), &integrationevents.ChequePaymentReturnedV1{TenantIDClaim: tid, OrderID: o.ID().String(),
		PaymentID: paid.PaymentID, ChequeID: paid.ChequeID, Presentation: 1, ByMembershipID: actor, ReturnedAtUTC: now()}))
	got, _ = orders.GetByID(t.Context(), tenant.ID(tid.String()), o.ID())
	require.Equal(t, order.StateQuotationApproved, got.State())

	malformed := *paid
	malformed.PaymentID = ""
	require.True(t, messaging.IsNonRetryable(s.HandleTake(t.Context(), &malformed)), "a line with no payment")
	unknown := *paid
	unknown.OrderID = uuid.NewString()
	require.True(t, messaging.IsNonRetryable(s.HandleTake(t.Context(), &unknown)), "an order that does not exist")
}
