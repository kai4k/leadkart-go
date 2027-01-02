package goodsreceipt_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

func canceller() memberid.ID { return memberid.ID(ids.NewV7().String()) }

// received is a receipt with one material line (500 cartons) and, when withMedicine, one medicine line
// confirmed into the batch "batch-1".
func received(t *testing.T, withMaterial, withMedicine bool) *goodsreceipt.GoodsReceipt {
	t.Helper()
	var lines []goodsreceipt.LineInput
	if withMaterial {
		lines = append(lines, carton())
	}
	if withMedicine {
		lines = append(lines, medicine())
	}
	g, err := goodsreceipt.New(input(lines...))
	require.NoError(t, err)
	if withMedicine {
		require.NoError(t, g.Confirm([]goodsreceipt.BatchOfLine{{LineNo: len(lines), BatchID: "batch-1"}}, now))
	}
	g.PullEvents()
	return g
}

func oneEvent[T goodsreceipt.Event](t *testing.T, g *goodsreceipt.GoodsReceipt) T {
	t.Helper()
	evs := g.PullEvents()
	require.Len(t, evs, 1)
	ev, ok := evs[0].(T)
	require.True(t, ok, "got %T", evs[0])
	return ev
}

func TestGoodsReceipt_RequestCancel_WithMaterialsStartsWithTheMaterialsStep(t *testing.T) {
	t.Parallel()
	g := received(t, true, true)
	attempt, by := ids.NewV7().String(), canceller()
	require.NoError(t, g.RequestCancel("  wrong supplier  ", by, attempt, now))
	require.Equal(t, goodsreceipt.StatusCancelling, g.Status())
	c := g.Cancellation()
	require.Equal(t, goodsreceipt.CancelStepMaterials, c.Step)
	require.Equal(t, "wrong supplier", c.Reason)
	require.Equal(t, attempt, c.AttemptID)
	require.Equal(t, by, c.RequestedBy)
	ev := oneEvent[goodsreceipt.CancelStarted](t, g)
	require.Equal(t, attempt, ev.AttemptID)
	require.Equal(t, g.MaterialLines(), ev.Materials)
	require.Len(t, ev.Materials, 1)
	require.EqualValues(t, 500, ev.Materials[0].Quantity)
}

func TestGoodsReceipt_RequestCancel_ProductsOnlyGoesStraightToStock(t *testing.T) {
	t.Parallel()
	g := received(t, false, true)
	require.NoError(t, g.RequestCancel("wrong supplier", canceller(), ids.NewV7().String(), now))
	require.Equal(t, goodsreceipt.CancelStepStock, g.Cancellation().Step)
	ev := oneEvent[goodsreceipt.CancelRequested](t, g)
	require.Equal(t, []goodsreceipt.ReversedBatch{{BatchID: "batch-1", Quantity: 125, CostPaise: 500000}}, ev.Batches)
}

func TestGoodsReceipt_MaterialsWithdrawn_MaterialsOnlyIsCancelled(t *testing.T) {
	t.Parallel()
	g := received(t, true, false)
	attempt := ids.NewV7().String()
	require.NoError(t, g.RequestCancel("wrong supplier", canceller(), attempt, now))
	g.PullEvents()
	changed, err := g.MaterialsWithdrawn(attempt, now)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, goodsreceipt.StatusCancelled, g.Status())
	require.Equal(t, now, g.Cancellation().CancelledAt)
	require.Equal(t, "wrong supplier", oneEvent[goodsreceipt.Cancelled](t, g).Reason)
}

func TestGoodsReceipt_MaterialsWithdrawn_ThenStock(t *testing.T) {
	t.Parallel()
	g := received(t, true, true)
	attempt := ids.NewV7().String()
	require.NoError(t, g.RequestCancel("wrong supplier", canceller(), attempt, now))
	g.PullEvents()
	changed, err := g.MaterialsWithdrawn(attempt, now)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, goodsreceipt.StatusCancelling, g.Status())
	require.Equal(t, goodsreceipt.CancelStepStock, g.Cancellation().Step)
	require.True(t, g.Cancellation().MaterialsOut)
	oneEvent[goodsreceipt.CancelRequested](t, g)
	changed, err = g.MaterialsWithdrawn(attempt, now)
	require.NoError(t, err)
	require.False(t, changed, "a replay")
	require.Empty(t, g.PullEvents())
}

func TestGoodsReceipt_RequestCancel_Refusals(t *testing.T) {
	t.Parallel()
	failed := pending(t)
	require.NoError(t, failed.Fail(goodsreceipt.Failure{Code: goodsreceipt.FailureBatchExpired, LineNo: 2}, now))
	failed.PullEvents()
	billed := received(t, true, false)
	require.NoError(t, billed.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 1}}, now))
	billed.PullEvents()
	cancelling := received(t, true, false)
	require.NoError(t, cancelling.RequestCancel("r", canceller(), ids.NewV7().String(), now))
	cancelling.PullEvents()
	cancelled := received(t, true, false)
	attempt := ids.NewV7().String()
	require.NoError(t, cancelled.RequestCancel("r", canceller(), attempt, now))
	_, err := cancelled.MaterialsWithdrawn(attempt, now)
	require.NoError(t, err)
	cancelled.PullEvents()
	for name, tc := range map[string]struct {
		g      *goodsreceipt.GoodsReceipt
		reason string
		want   error
	}{
		"pending":      {pending(t), "r", goodsreceipt.ErrNotReceived},
		"failed":       {failed, "r", goodsreceipt.ErrNotReceived},
		"billed":       {billed, "r", goodsreceipt.ErrBilled},
		"cancelling":   {cancelling, "r", goodsreceipt.ErrCancelInProgress},
		"cancelled":    {cancelled, "r", goodsreceipt.ErrAlreadyCancelled},
		"blank reason": {received(t, true, false), "  ", goodsreceipt.ErrInvalid},
		"long reason":  {received(t, true, false), strings.Repeat("a", 501), goodsreceipt.ErrInvalid},
	} {
		version := tc.g.Version()
		require.ErrorIs(t, tc.g.RequestCancel(tc.reason, canceller(), ids.NewV7().String(), now), tc.want, name)
		require.Equal(t, version, tc.g.Version(), name)
		require.Empty(t, tc.g.PullEvents(), name)
	}
}

func TestGoodsReceipt_ConfirmCancel_ReplayIsNoChange(t *testing.T) {
	t.Parallel()
	g := received(t, false, true)
	attempt := ids.NewV7().String()
	require.NoError(t, g.RequestCancel("r", canceller(), attempt, now))
	g.PullEvents()
	changed, err := g.ConfirmCancel(attempt, now)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, goodsreceipt.StatusCancelled, g.Status())
	oneEvent[goodsreceipt.Cancelled](t, g)
	changed, err = g.ConfirmCancel(attempt, now)
	require.NoError(t, err)
	require.False(t, changed)
	require.Empty(t, g.PullEvents())
}

func TestGoodsReceipt_FailCancel_RestoresMaterialsOnlyWhenTheyWereOut(t *testing.T) {
	t.Parallel()
	for name, withdrawn := range map[string]bool{"materials out": true, "materials not yet out": false} {
		g := received(t, true, true)
		attempt := ids.NewV7().String()
		require.NoError(t, g.RequestCancel("r", canceller(), attempt, now), name)
		if withdrawn {
			_, err := g.MaterialsWithdrawn(attempt, now)
			require.NoError(t, err, name)
		}
		g.PullEvents()
		changed, err := g.FailCancel(attempt, "insufficient_stock", "batch-1", "B1", 7, now)
		require.NoError(t, err, name)
		require.True(t, changed, name)
		require.Equal(t, goodsreceipt.StatusReceived, g.Status(), name)
		c := g.Cancellation()
		require.Equal(t, "insufficient_stock", c.FailureCode, name)
		require.EqualValues(t, 7, c.FailureShortQty, name)
		ev := oneEvent[goodsreceipt.CancelFailed](t, g)
		require.Equal(t, withdrawn, ev.RestoreMaterials, name)
		require.Len(t, ev.Materials, 1, name)
		changed, err = g.FailCancel(attempt, "insufficient_stock", "", "", 0, now)
		require.NoError(t, err, name)
		require.False(t, changed, name)
		// a new attempt clears the previous failure
		require.NoError(t, g.RequestCancel("again", canceller(), ids.NewV7().String(), now), name)
		require.Empty(t, g.Cancellation().FailureCode, name)
	}
}

func TestGoodsReceipt_StaleAttemptAnswerIsIgnored(t *testing.T) {
	t.Parallel()
	g := received(t, true, true)
	require.NoError(t, g.RequestCancel("r", canceller(), ids.NewV7().String(), now))
	g.PullEvents()
	stale := ids.NewV7().String()
	for name, answer := range map[string]func() (bool, error){
		"withdrawn": func() (bool, error) { return g.MaterialsWithdrawn(stale, now) },
		"confirm":   func() (bool, error) { return g.ConfirmCancel(stale, now) },
		"fail":      func() (bool, error) { return g.FailCancel(stale, "x", "", "", 0, now) },
	} {
		changed, err := answer()
		require.NoError(t, err, name)
		require.False(t, changed, name)
		require.Empty(t, g.PullEvents(), name)
	}
}

func TestGoodsReceipt_ResendCancel_RepeatsTheStepInHand(t *testing.T) {
	t.Parallel()
	g := received(t, true, true)
	require.ErrorIs(t, g.ResendCancel(now), goodsreceipt.ErrNotCancelling)
	attempt := ids.NewV7().String()
	require.NoError(t, g.RequestCancel("r", canceller(), attempt, now))
	g.PullEvents()
	require.NoError(t, g.ResendCancel(now.Add(1)))
	require.Equal(t, attempt, oneEvent[goodsreceipt.CancelStarted](t, g).AttemptID)
	require.Equal(t, now.Add(1), g.Cancellation().RequestedAt)
}

func TestGoodsReceipt_ApplyBilling_RefusesUnlessReceived(t *testing.T) {
	t.Parallel()
	g := received(t, true, false)
	require.NoError(t, g.RequestCancel("r", canceller(), ids.NewV7().String(), now))
	require.ErrorIs(t, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 1}}, now), goodsreceipt.ErrNotReceived)
}

func TestGoodsReceipt_Abandon_APendingReceiptAsksInventoryToRefuseItsRequest(t *testing.T) {
	t.Parallel()
	g := pending(t)
	g.PullEvents()
	by := canceller()

	require.NoError(t, g.Abandon(by, now))
	require.Equal(t, goodsreceipt.StatusPending, g.Status(), "only Inventory's answer settles it")
	got := g.PullEvents()
	require.Len(t, got, 1)
	ev := got[0].(goodsreceipt.Abandoned)
	require.Equal(t, g.ID().String(), ev.RequestID)
	require.False(t, ev.Cancel)
	require.Equal(t, by, ev.RequestedBy)
}

func TestGoodsReceipt_Abandon_ACancellationWaitingForStockAsksInventory(t *testing.T) {
	t.Parallel()
	g := received(t, false, true)
	attempt := ids.NewV7().String()
	require.NoError(t, g.RequestCancel("wrong entry", canceller(), attempt, now))
	g.PullEvents()

	require.NoError(t, g.Abandon(canceller(), now))
	ev := g.PullEvents()[0].(goodsreceipt.Abandoned)
	require.Equal(t, attempt, ev.RequestID)
	require.True(t, ev.Cancel)
	require.Equal(t, goodsreceipt.StatusCancelling, g.Status())
}

func TestGoodsReceipt_Abandon_ACancellationStillAtMaterialsStopsHere(t *testing.T) {
	t.Parallel()
	g := received(t, true, true)
	require.NoError(t, g.RequestCancel("wrong entry", canceller(), ids.NewV7().String(), now))
	g.PullEvents()

	require.NoError(t, g.Abandon(canceller(), now))
	require.Equal(t, goodsreceipt.StatusReceived, g.Status())
	require.Equal(t, "abandoned", g.Cancellation().FailureCode)
	require.False(t, g.PullEvents()[0].(goodsreceipt.CancelFailed).RestoreMaterials)
}

func TestGoodsReceipt_Abandon_NothingWaitingIsRefused(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, received(t, false, true).Abandon(canceller(), now), goodsreceipt.ErrNotPending)
}
