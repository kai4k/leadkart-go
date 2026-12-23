//go:build integration

package hosttest

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// stored is the order as Orders keeps it.
func (o TokenOrder) Stored(t *testing.T) *order.Order {
	t.Helper()
	repo := ordersadapters.NewOrderRepository(o.F.Pool, pg.NewTransactor(o.F.Pool))
	got, err := repo.GetByID(tenancy.WithID(t.Context(), tenancy.ID(o.Owner.TenantID)), tenancy.ID(o.Owner.TenantID), order.ID(o.OrderID))
	if err != nil {
		t.Fatalf("load the order: %v", err)
	}
	return got
}
