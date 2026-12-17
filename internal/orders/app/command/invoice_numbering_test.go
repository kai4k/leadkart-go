package command_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
)

// An invoice issued on 1 April at 00:10 IST (still 31 March in UTC) is numbered in the new financial
// year's series: the handler hands the allocator the instant, and the year is the company's business
// day's (S05 / Q4).
func TestInvoiceOrder_NumbersInTheFinancialYearOfTheISTBusinessDay(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := confirmedOrder(t)
	require.NoError(t, command.NewPackOrderHandler(fakeUoW{}, orders, &fakeEnqueuer{}, stockFresh(), now).Handle(t.Context(), command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor,
	}))
	firstMinutesOfApril := func() time.Time { return time.Date(2027, time.March, 31, 18, 40, 0, 0, time.UTC) }
	h := command.NewInvoiceOrderHandler(fakeUoW{}, orders, invoicetest.NewFakeRepository(), invoicenumbertest.NewFakeAllocator(),
		invoiceDeps(stockFresh()), firstMinutesOfApril, invID)

	res, err := h.Handle(t.Context(), command.InvoiceOrderCommand{TenantID: tid, OrderID: orderID, IssuedByMembership: actor, Author: invoice.Issuer{MembershipID: actor}})

	require.NoError(t, err)
	require.Equal(t, "INV/27-28/00001", res.NumberDisplay)
}
