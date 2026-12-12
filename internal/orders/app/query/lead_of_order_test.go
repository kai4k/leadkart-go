package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

type orderLeads map[string]string

func (f orderLeads) LeadOfOrder(_ context.Context, _ tenancy.ID, orderID string) (string, bool, error) {
	lead, ok := f[orderID]
	return lead, ok, nil
}

func TestLeadOfOrder_UnknownOrderIsNotFound(t *testing.T) {
	t.Parallel()
	h := query.NewLeadOfOrderHandler(orderLeads{"o-1": "lead-1"})
	tid := tenant.ID("t-1")

	got, err := h.Handle(t.Context(), query.LeadOfOrderQuery{TenantID: tid, OrderID: "o-1"})
	require.NoError(t, err)
	require.True(t, got.Found)
	require.Equal(t, "lead-1", got.LeadID)

	got, err = h.Handle(t.Context(), query.LeadOfOrderQuery{TenantID: tid, OrderID: "o-unknown"})
	require.NoError(t, err)
	require.False(t, got.Found, "an unknown order is not an order without a lead")
	require.Empty(t, got.LeadID)
}
