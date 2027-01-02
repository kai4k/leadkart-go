package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

func (r *requestRig) reverse() command.ReverseGoodsReceiptHandler {
	return command.NewReverseGoodsReceiptHandler(r.uow, r.requests, r.batches, r.movements, r.outbox, fixedClock, testNewMovementID)
}

func reversalCmd(r *requestRig, batches ...command.BatchQuantity) command.ReverseGoodsReceiptCommand {
	return command.ReverseGoodsReceiptCommand{TenantID: r.tid, RequestID: uuid.New(), ReceiptID: uuid.New(), Number: "GRN-0001", Actor: r.actor, Batches: batches}
}

func take(b *batch.Batch, qty int64) command.BatchQuantity {
	return command.BatchQuantity{BatchID: b.ID(), Quantity: qty}
}

func TestReverseGoodsReceipt_TakesEveryBatchDown(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p := seedProduct(t, r.products, r.tid, r.actor, "RV-OK")
	a := seedBatchWithStock(t, r.batches, p, r.actor, "LOT-A", 30)
	b := seedBatchWithStock(t, r.batches, p, r.actor, "LOT-B", 20)
	cmd := reversalCmd(r, take(a, 10), take(b, 20))

	require.NoError(t, r.reverse().Handle(t.Context(), cmd))

	got := only[integrationevents.PurchasedStockReversedV1](t, r)
	require.Equal(t, cmd.ReceiptID, got.ReceiptID)
	require.EqualValues(t, 20, a.QuantityOnHand())
	require.Zero(t, b.QuantityOnHand())
	require.Equal(t, 2, r.movements.AddCalls)
	require.Equal(t, stockrequest.OutcomeDone, r.decided(t, cmd.RequestID).Outcome())
}

// Two lines of one receipt in one batch leave with their summed value.
func TestReverseGoodsReceipt_TakesTheReceiptsValueOut(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p := seedProduct(t, r.products, r.tid, r.actor, "RV-COST")
	a := seedBatchWithStock(t, r.batches, p, r.actor, "LOT-A", 0)
	require.NoError(t, a.ReceivePurchase(10, 100, fixedClock(), fixedClock()))
	require.NoError(t, a.ReceivePurchase(10, 200, fixedClock(), fixedClock()))
	half := command.BatchQuantity{BatchID: a.ID(), Quantity: 5, CostPaise: 1000}

	require.NoError(t, r.reverse().Handle(t.Context(), reversalCmd(r, half, half)))

	cost, _ := a.PurchasePricePaise()
	require.EqualValues(t, 100, cost)
}

func TestReverseGoodsReceipt_RefusesAndMovesNothingWhenStockWasUsed(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p := seedProduct(t, r.products, r.tid, r.actor, "RV-NO")
	a := seedBatchWithStock(t, r.batches, p, r.actor, "LOT-A", 30)
	b := seedBatchWithStock(t, r.batches, p, r.actor, "LOT-B", 5)
	cmd := reversalCmd(r, take(a, 10), take(b, 20))

	require.NoError(t, r.reverse().Handle(t.Context(), cmd))

	refused := only[integrationevents.PurchaseReversalRefusedV1](t, r)
	require.Equal(t, string(stockrequest.ReasonStockMoved), refused.Reason)
	require.Equal(t, "LOT-B", refused.BatchNumber)
	require.EqualValues(t, 15, refused.ShortQty)
	require.EqualValues(t, 30, a.QuantityOnHand(), "the first batch did not move")
	require.Zero(t, r.movements.AddCalls)
}
