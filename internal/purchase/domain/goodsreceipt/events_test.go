package goodsreceipt_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

func TestGoodsReceipt_StepsRecordTheirFact(t *testing.T) {
	t.Parallel()
	g, err := goodsreceipt.New(input(medicine()))
	require.NoError(t, err)
	require.IsType(t, goodsreceipt.Recorded{}, g.PullEvents()[0], "a medicine taking units waits for Inventory")
	require.NoError(t, g.Confirm([]goodsreceipt.BatchOfLine{{LineNo: 1, BatchID: "11111111-1111-7111-8111-111111111111"}}, now))
	require.Equal(t, goodsreceipt.Received{ReceiptID: g.ID(), TenantID: g.TenantID(), SupplierID: g.SupplierID(), At: now}, g.PullEvents()[0])
	require.NoError(t, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 60}}, now))
	evs := g.PullEvents()
	require.Len(t, evs, 1)
	require.Equal(t, goodsreceipt.Billed{ReceiptID: g.ID(), TenantID: g.TenantID(), SupplierID: g.SupplierID(), At: now}, evs[0])

	f, err := goodsreceipt.New(input(medicine()))
	require.NoError(t, err)
	f.PullEvents()
	require.NoError(t, f.Fail(goodsreceipt.Failure{Code: goodsreceipt.FailureProductInactive, LineNo: 1}, now))
	require.IsType(t, goodsreceipt.Failed{}, f.PullEvents()[0])
}
