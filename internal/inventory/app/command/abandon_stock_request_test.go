package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

func TestAbandonStockRequest_RefusesAnUndecidedRequestSoALateOneMovesNothing(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	a := r.quarantined(t, "AB-A", 40)
	late := returnCmd(r, command.BatchQuantity{BatchID: a.ID(), Quantity: 30})

	require.NoError(t, r.abandon().Handle(t.Context(), command.AbandonStockRequestCommand{TenantID: late.TenantID,
		RequestID: late.RequestID, Kind: stockrequest.KindMakerReturn, SourceID: late.RequestID.String(), Actor: late.Actor}))
	require.Equal(t, "abandoned", only[integrationevents.StockReturnRefusedV1](t, r).Reason)

	r.outbox.events = nil
	require.NoError(t, r.returns().Handle(t.Context(), late))
	require.Equal(t, "abandoned", only[integrationevents.StockReturnRefusedV1](t, r).Reason)
	require.EqualValues(t, 100, a.QuantityOnHand())
}

func TestAbandonStockRequest_ARequestAlreadyDecidedKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	a := r.quarantined(t, "AB-B", 40)
	done := returnCmd(r, command.BatchQuantity{BatchID: a.ID(), Quantity: 30})
	require.NoError(t, r.returns().Handle(t.Context(), done))
	r.outbox.events = nil

	require.NoError(t, r.abandon().Handle(t.Context(), command.AbandonStockRequestCommand{TenantID: done.TenantID,
		RequestID: done.RequestID, Kind: stockrequest.KindMakerReturn, SourceID: done.RequestID.String(), Actor: done.Actor}))
	require.Equal(t, done.RequestID, only[integrationevents.StockReturnedToMakerV1](t, r).NoteID)
}

func TestAbandonStockRequest_AnswersInTheShapeOfItsKind(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	receipt, attempt, source := uuid.New(), uuid.New(), uuid.New()
	base := returnCmd(r)
	require.NoError(t, r.abandon().Handle(t.Context(), command.AbandonStockRequestCommand{TenantID: base.TenantID,
		RequestID: receipt, Kind: stockrequest.KindPurchaseReceipt, SourceID: receipt.String(), Actor: base.Actor}))
	require.Equal(t, receipt, only[integrationevents.PurchasedStockRefusedV1](t, r).ReceiptID)

	r.outbox.events = nil
	require.NoError(t, r.abandon().Handle(t.Context(), command.AbandonStockRequestCommand{TenantID: base.TenantID,
		RequestID: attempt, Kind: stockrequest.KindPurchaseReversal, SourceID: source.String(), Actor: base.Actor}))
	got := only[integrationevents.PurchaseReversalRefusedV1](t, r)
	require.Equal(t, attempt, got.RequestID)
	require.Equal(t, source, got.ReceiptID)
}

func TestAbandonStockRequest_ACustomerReturnReversalIsAnsweredRefused(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	attempt, note := uuid.New(), uuid.New()
	base := returnCmd(r)

	require.NoError(t, r.abandon().Handle(t.Context(), command.AbandonStockRequestCommand{TenantID: base.TenantID,
		RequestID: attempt, Kind: stockrequest.KindCustomerReturnReversal, SourceID: note.String(), Actor: base.Actor}))

	got := only[integrationevents.CustomerReturnReversalRefusedV1](t, r)
	require.Equal(t, attempt, got.RequestID)
	require.Equal(t, note, got.CreditNoteID)
	require.Equal(t, "abandoned", got.Reason)
}
