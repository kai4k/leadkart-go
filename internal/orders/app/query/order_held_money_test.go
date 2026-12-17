package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

type fakeCancelMoney struct {
	facts    order.MoneyFacts
	cheques  []order.ChequeRef
	asked    int
	returned int64
}

func (f *fakeCancelMoney) GetOrderMoneyFacts(context.Context, tenant.ID, string, string) (order.MoneyFacts, error) {
	f.asked++
	return f.facts, nil
}

func (f *fakeCancelMoney) ChequeReturnedSincePaise(context.Context, tenant.ID, string, time.Time) (int64, error) {
	return f.returned, nil
}

func (f *fakeCancelMoney) ListChequesInHandForOrder(context.Context, tenant.ID, string) ([]order.ChequeRef, error) {
	return f.cheques, nil
}

// The order read's held money: what a cancel would free, the receipts earmarked to the order, and the choices the cancel
// command accepts now (the same rule); absent when nothing is held, when the order cannot be cancelled, or once it is.
func TestOrderHeldMoney(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	rcts := []query.HeldReceiptView{{ID: uuid.NewString(), Number: "RCT-0001", AmountPaise: 5_000}}
	read := func(f *fakeCancelMoney, state string) *query.HeldMoneyView {
		t.Helper()
		v, err := query.NewOrderHeldMoneyHandler(f).Handle(t.Context(), query.OrderHeldMoneyQuery{TenantID: tid,
			Order: query.OrderView{ID: uuid.NewString(), State: state}, Earmarked: rcts})
		require.NoError(t, err)
		return v
	}

	held := &fakeCancelMoney{facts: order.MoneyFacts{State: order.StateConfirmed, EarmarkedPaise: 5_000}}
	require.Equal(t, &query.HeldMoneyView{AmountPaise: 5_000, Receipts: rcts, Choices: []string{"keep_as_advance", "refund"}}, read(held, "confirmed"))

	blocked := &fakeCancelMoney{facts: held.facts, cheques: []order.ChequeRef{{ID: uuid.NewString()}}}
	require.Equal(t, &query.HeldMoneyView{AmountPaise: 5_000, Receipts: rcts, BlockedBy: "cheques_in_hand"}, read(blocked, "confirmed"))

	require.Nil(t, read(&fakeCancelMoney{facts: order.MoneyFacts{State: order.StateConfirmed}}, "confirmed"), "nothing held")
	for _, s := range []string{"cancelled", "complete", "dispatching"} {
		f := &fakeCancelMoney{facts: held.facts}
		require.Nil(t, read(f, s), s)
		require.Zero(t, f.asked, "%s: no read", s)
	}
}
