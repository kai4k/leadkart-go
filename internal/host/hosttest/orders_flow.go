//go:build integration

package hosttest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/inventorytest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// ordersSampleItems seeds a product in the token's company (list rate ₹90, MRP ₹100 on its one
// batch, GST 18%) and answers one line of ten units of it: every price on a quotation line comes
// from the product master (approvals, price integrity), so a quote needs a real product.
func OrdersSampleItems(t *testing.T, f HTTPFixture, tok string) []ordersports.QuotationLineRequest {
	t.Helper()
	return []ordersports.QuotationLineRequest{{ProductID: f.seedPricedProduct(t, TenantOfToken(t, tok), 10000, 9000), Quantity: 10}}
}

// seedPricedProduct inserts a product with the given list rate and one sellable batch printing mrp (the
// quotation's MRP is the lowest among the batches that can ship).
func (f HTTPFixture) seedPricedProduct(t *testing.T, tenantID string, mrp, listRate int64) string {
	t.Helper()
	var id string
	err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) (err error) {
		id, err = inventorytest.SeedPricedProduct(ctx, tx, tenancy.ID(tenantID), mrp, listRate)
		return err
	})
	if err != nil {
		t.Fatalf("seed product: %v", err)
	}
	return id
}
