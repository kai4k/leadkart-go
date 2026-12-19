package goodsreceipt_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

func TestGoodsReceipt_UnapplyBilling_BackToUnbilledOrPartBilled(t *testing.T) {
	t.Parallel()
	g := received(t, false, true)
	first, second := ids.NewV7().String(), ids.NewV7().String()
	require.NoError(t, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 60}}, now))
	require.NoError(t, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 10}}, now))
	g.PullEvents()

	changed, err := g.UnapplyBilling(first, []goodsreceipt.BillQty{{LineNo: 1, Qty: 60}}, now)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, goodsreceipt.PartBilled, g.Billing())
	require.EqualValues(t, 10, g.Lines()[0].BilledQty)
	require.Equal(t, []string{first}, g.ReleasedBills())
	require.Equal(t, first, oneEvent[goodsreceipt.BillingReversed](t, g).BillID)

	version := g.Version()
	changed, err = g.UnapplyBilling(first, []goodsreceipt.BillQty{{LineNo: 1, Qty: 60}}, now)
	require.NoError(t, err)
	require.False(t, changed, "a replay lowers nothing")
	require.Equal(t, version, g.Version())
	require.EqualValues(t, 10, g.Lines()[0].BilledQty)

	_, err = g.UnapplyBilling(second, []goodsreceipt.BillQty{{LineNo: 1, Qty: 11}}, now)
	require.ErrorIs(t, err, goodsreceipt.ErrInvalid)
	require.EqualValues(t, 10, g.Lines()[0].BilledQty)

	changed, err = g.UnapplyBilling(second, []goodsreceipt.BillQty{{LineNo: 1, Qty: 10}}, now)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, goodsreceipt.Unbilled, g.Billing())
}
