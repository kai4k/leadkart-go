package query_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// orderMoneyFake answers one order's money facts and cheques, and the receipt left out of the earmarked figures.
type orderMoneyFake struct {
	facts   order.MoneyFacts
	cheques []order.ChequeRef
	except  []string
}

func (f *orderMoneyFake) GetOrderMoneyFacts(_ context.Context, _ tenant.ID, _, exceptReceiptID string) (order.MoneyFacts, error) {
	f.except = append(f.except, exceptReceiptID)
	return f.facts, nil
}

func (f *orderMoneyFake) ListChequesInHandForOrder(context.Context, tenant.ID, string) ([]order.ChequeRef, error) {
	return f.cheques, nil
}

// The money a cancel frees, measured in one read (F2): invoiced 100,000 with a token of 30,000 applied frees 30,000, and
// still 30,000 when 10,000 of the rest is written off (a written-off part is never freed); delivered and overpaid by
// 2,000 frees 2,000; invoiced with its receivable not open yet (F4) frees a cleared cheque of 5,000 and a held token of
// 3,000. Every earmarked receipt counts (none is left out).
func TestMoneyOnOrder_MeasuresTheMoneyTheCancelFrees(t *testing.T) {
	t.Parallel()
	tid, oid := tenant.ID(uuid.NewString()), uuid.NewString()
	for _, c := range []struct {
		name  string
		facts order.MoneyFacts
		want  int64
	}{
		{"invoiced, token applied", order.MoneyFacts{State: order.StateInvoiced, Invoiced: true, ReceivableOpen: true, BilledPaise: 100_000,
			OutstandingPaise: 70_000}, 30_000},
		{"written off 10,000 of it", order.MoneyFacts{State: order.StateInvoiced, Invoiced: true, ReceivableOpen: true, BilledPaise: 100_000,
			WrittenOffPaise: 10_000, OutstandingPaise: 60_000}, 30_000},
		{"delivered at -2,000", order.MoneyFacts{State: order.StateDelivered, Invoiced: true, ReceivableOpen: true, BilledPaise: 100_000,
			OutstandingPaise: -2_000}, 2_000},
		{"invoice without receivable, cheque 5,000 + held 3,000", order.MoneyFacts{State: order.StateInvoiced, Invoiced: true,
			NetPaymentsPaise: 5_000, EarmarkedPaise: 3_000}, 8_000},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			money := &orderMoneyFake{facts: c.facts}
			got, err := query.NewMoneyOnOrderHandler(money).Handle(t.Context(), query.MoneyOnOrderQuery{TenantID: tid, OrderID: oid})
			require.NoError(t, err)
			require.Equal(t, c.want, got)
			require.Equal(t, []string{""}, money.except, "one read, no receipt left out")
		})
	}
}

// The cheques allocated to an order not cleared yet (money coming, F3) are answered as the domain's order.ChequeRef.
func TestChequesInHandForOrder(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	money := &orderMoneyFake{cheques: []order.ChequeRef{{ID: id, Number: "000123", AmountPaise: 5_000, Status: "deposited"}}}
	got, err := query.NewChequesInHandForOrderHandler(money).Handle(t.Context(), query.ChequesInHandForOrderQuery{TenantID: tenant.ID(uuid.NewString()), OrderID: uuid.NewString()})
	require.NoError(t, err)
	require.Equal(t, []order.ChequeRef{{ID: id, Number: "000123", AmountPaise: 5_000, Status: "deposited"}}, got)
}
