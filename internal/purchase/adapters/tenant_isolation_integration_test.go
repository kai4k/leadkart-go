//go:build integration

// arch-test:no-timeout-needed — same rationale as money_lock_integration_test.go: go test's -timeout plus t.Context().
//
// arch-test:sql-contract — a purchase document of one tenant is unreadable and unwritable by another.

package adapters_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
)

func TestPurchaseDocuments_AnotherTenantCanNeitherReadNorUpdate(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx, pool, other := t.Context(), purchasePool(t), tenancy.ID(ids.NewV7().String())
	receipts, bills := adapters.NewGoodsReceiptRepository(pool, b.tx), adapters.NewBillRepository(pool, b.tx)
	challans := adapters.NewJobWorkRepository(pool, b.tx)
	g := b.receipt(b.supplier, 1, "DC-1", listDay(1), false)
	x := b.supplierBill(b.supplier, 1, "INV-1", listDay(2), g.ID().String())
	c := b.challan(b.supplier, 1, listDay(3))

	_, err := receipts.GetByID(ctx, other, g.ID())
	require.ErrorIs(t, err, goodsreceipt.ErrNotFound)
	require.ErrorIs(t, receipts.UpdateByID(ctx, other, g.ID(), func(*goodsreceipt.GoodsReceipt) (bool, error) {
		t.Error("another tenant's receipt reached the mutator")
		return false, nil
	}), goodsreceipt.ErrNotFound)

	_, err = bills.GetByID(ctx, other, x.ID())
	require.ErrorIs(t, err, bill.ErrNotFound)
	require.ErrorIs(t, b.tx.WithinTenantTx(ctx, other, func(ctx context.Context) error {
		if err := adapters.NewSupplierMoneyLock(pool).LockMoney(ctx, other, b.supplier.String()); err != nil {
			return err
		}
		return bills.UpdateByID(ctx, other, x.ID(), func(*bill.Bill) (bool, error) {
			t.Error("another tenant's bill reached the mutator")
			return false, nil
		})
	}), bill.ErrNotFound)

	_, err = challans.GetByID(ctx, other, c.ID())
	require.ErrorIs(t, err, jobwork.ErrNotFound)
	require.ErrorIs(t, challans.UpdateByID(ctx, other, c.ID(), func(*jobwork.Challan) (bool, error) {
		t.Error("another tenant's challan reached the mutator")
		return false, nil
	}), jobwork.ErrNotFound)
}
