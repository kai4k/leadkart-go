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
	require.IsType(t, goodsreceipt.Posted{}, g.PullEvents()[0])
	require.NoError(t, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 60}}, now))
	evs := g.PullEvents()
	require.Len(t, evs, 1)
	require.IsType(t, goodsreceipt.Billed{}, evs[0])
}
