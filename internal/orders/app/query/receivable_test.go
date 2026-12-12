package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

type receivableRows map[string]*query.OrderReceivableView

func (r receivableRows) ReceivableOf(_ context.Context, _ tenant.ID, invoiceID string) (*query.OrderReceivableView, error) {
	if v, ok := r[invoiceID]; ok {
		return v, nil
	}
	return nil, query.ErrOrderReceivableNotFound
}

func TestOrderReceivable_NoInvoiceOrNoRowIsNothingOwed(t *testing.T) {
	t.Parallel()
	owed := &query.OrderReceivableView{BilledPaise: 1000, OutstandingPaise: 400}
	h := query.NewOrderReceivableHandler(receivableRows{"inv-1": owed})

	got, err := h.Handle(t.Context(), query.OrderReceivableQuery{TenantID: "t-1", InvoiceID: "inv-1"})
	require.NoError(t, err)
	require.Equal(t, owed, got)

	got, err = h.Handle(t.Context(), query.OrderReceivableQuery{TenantID: "t-1"})
	require.NoError(t, err)
	require.Nil(t, got, "an order with no invoice owes nothing")

	got, err = h.Handle(t.Context(), query.OrderReceivableQuery{TenantID: "t-1", InvoiceID: "inv-9"})
	require.NoError(t, err)
	require.Nil(t, got, "the projection holds no row yet")
}
