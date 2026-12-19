package command_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

type callLog []string

type recordingLock struct{ calls *callLog }

func (l recordingLock) LockMaterials(context.Context, tenant.ID) error {
	*l.calls = append(*l.calls, "lock")
	return nil
}

type recordingMaterials struct {
	material.Repository
	calls *callLog
}

func (r recordingMaterials) GetByID(ctx context.Context, tenantID tenant.ID, id material.ID) (*material.Material, error) {
	*r.calls = append(*r.calls, "read")
	return r.Repository.GetByID(ctx, tenantID, id)
}

func (r recordingMaterials) UpdateByID(ctx context.Context, tenantID tenant.ID, id material.ID, fn func(*material.Material) (bool, error)) error {
	*r.calls = append(*r.calls, "write")
	return r.Repository.UpdateByID(ctx, tenantID, id, fn)
}

// The company's packing-material lock is taken before any material row is read or written.
func TestPostGoodsReceipt_TakesTheMaterialLockBeforeAnyMaterial(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, carton := w.packingMaker("29"), w.carton(0)
	var calls callLog
	h := command.NewPostGoodsReceiptHandler(w.uow, recordingLock{&calls}, w.receipts, w.orders, w.suppliers,
		recordingMaterials{Repository: w.materials, calls: &calls}, w.products, w.judge, w.nums, w.limits, clock,
		func() goodsreceipt.ID { return goodsreceipt.ID(newID()) }, newID)
	_, err := h.Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		SupplierRef: "DC-1", ReceivedOn: fixedNow,
		Lines: []command.ReceiptLine{{Kind: goodsreceipt.LineMaterial, ItemID: carton.String(), ReceivedQty: 10, RatePaise: 200}}})
	require.NoError(t, err)
	require.NotEmpty(t, calls)
	require.Equal(t, "lock", calls[0])
	require.Contains(t, calls, "write")
}
