package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// racingBatches is a batch repository another path writes to between the receipt's judge and its write:
// the first lookup of a batch number does not see the batch (the judge read before it was committed), the
// later ones do. underLock, when set, is the batch the row lock reads (another path changed it since the
// judge looked).
type racingBatches struct {
	batch.Repository
	hidden    int
	underLock *batch.Batch
}

func (r *racingBatches) GetByProductAndNumber(ctx context.Context, tid tenant.ID, p product.ID, number string) (*batch.Batch, error) {
	if r.hidden > 0 {
		r.hidden--
		return nil, batch.ErrNotFound
	}
	return r.Repository.GetByProductAndNumber(ctx, tid, p, number)
}

func (r *racingBatches) UpdateByID(ctx context.Context, tid tenant.ID, id batch.ID, fn func(*batch.Batch) (bool, error)) error {
	if r.underLock == nil {
		return r.Repository.UpdateByID(ctx, tid, id, fn)
	}
	_, err := fn(r.underLock)
	return err
}

// theConflictingBatch is the batch the other path committed: the printed expiry the line states, another MRP.
func theConflictingBatch(t *testing.T, rig *requestRig) (*product.Product, *batch.Batch) {
	t.Helper()
	p := seedProduct(t, rig.products, rig.tid, rig.actor, "RC-RACE-1")
	return p, seedBatch(t, rig.batches, p, rig.actor, "LOT-C") // expiry 2028-01-31, MRP 25000
}

func TestReceiveGoodsReceipt_ABatchCommittedAfterTheJudgeIsNeverMergedInto(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p, conflicting := theConflictingBatch(t, r)
	racing := &racingBatches{Repository: r.batches, hidden: 1}
	h := command.NewReceiveGoodsReceiptHandler(r.uow, r.requests, r.products, racing, r.movements, policytest.Default(), r.outbox, fixedClock, testNewBatchID, testNewMovementID)
	line := receiptLine(1, p, "LOT-C") // MRP 12000: not the batch that was committed
	cmd := receiptCmd(r, line)

	err := h.Handle(t.Context(), cmd)

	require.ErrorIs(t, err, batch.ErrBatchNumberTaken, "the judge saw no batch, the write found one: retry")
	require.Empty(t, r.outbox.events)
	require.Empty(t, r.requests.Requests)
	require.Zero(t, conflicting.QuantityOnHand(), "nothing was merged into the other path's batch")
	require.Zero(t, r.movements.AddCalls)

	require.NoError(t, h.Handle(t.Context(), cmd), "the retry judges against the batch that is there")
	refused := only[integrationevents.PurchasedStockRefusedV1](t, r)
	require.Equal(t, string(stockrequest.ReasonBatchMismatch), refused.Reason)
	require.Equal(t, 1, refused.LineNo)
	require.Zero(t, conflicting.QuantityOnHand())
	require.Equal(t, stockrequest.OutcomeRefused, r.decided(t, cmd.RequestID).Outcome())
}

func TestReceiveGoodsReceipt_ABatchChangedUnderTheRowLockIsJudgedAgain(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p, seeded := theConflictingBatch(t, r)
	// what the lock reads: the batch another path made with another MRP
	other, err := batch.New(seeded.ID(), p.ID(), r.tid, r.actor, batch.Spec{BatchNumber: "LOT-C", ManufactureDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		ExpiryDate: seeded.ExpiryDate(), ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: 99999, PurchasePricePaise: 1}, fixedNow)
	require.NoError(t, err)
	racing := &racingBatches{Repository: r.batches, underLock: other}
	h := command.NewReceiveGoodsReceiptHandler(r.uow, r.requests, r.products, racing, r.movements, policytest.Default(), r.outbox, fixedClock, testNewBatchID, testNewMovementID)
	line := receiptLine(1, p, "LOT-C")
	line.MRPPaise = 25000 // what the judge read: it matches

	err = h.Handle(t.Context(), receiptCmd(r, line))

	require.ErrorIs(t, err, command.ErrBatchMismatch, "judged again under the lock: returned, so the retry judges and refuses")
	require.Empty(t, r.outbox.events)
	require.Zero(t, r.movements.AddCalls)
	require.Zero(t, seeded.QuantityOnHand())
}

func TestReceivePurchasedStock_ABatchCommittedAfterTheJudgeIsNeverMergedInto(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p, conflicting := theConflictingBatch(t, r)
	racing := &racingBatches{Repository: r.batches, hidden: 1}
	h := command.NewReceivePurchasedStockHandler(r.products, racing, r.movements, policytest.Default(), fixedClock, testNewBatchID, testNewMovementID)
	cmd := command.ReceivePurchasedStockCommand{
		TenantID: r.tid, ProductID: p.ID(), ActorMembershipID: r.actor, BatchNumber: "LOT-C",
		ManufactureDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ExpiryDate: conflicting.ExpiryDate(),
		ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: 12000, LandedRatePaise: 4000, Quantity: 10, SourceReference: "GRN-0001",
	}

	_, err := h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, batch.ErrBatchNumberTaken)
	require.Zero(t, conflicting.QuantityOnHand())

	_, err = h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, command.ErrBatchMismatch, "the bridge path keeps its mismatch refusal")
	require.Zero(t, conflicting.QuantityOnHand())
	require.Zero(t, r.movements.AddCalls)
}
