package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

func TestReturnStockToMaker_TakesQuarantinedUnitsOnly(t *testing.T) {
	t.Parallel()
	products, batches, movements := newFakeProductRepo(), newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, products, tid, actor, "RT-1")
	b := seedBatchExpiryStock(t, batches, p, actor, "LOT-R", time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC), 100)
	h := command.NewReturnStockToMakerHandler(batches, movements, policytest.Default(),
		func() time.Time { return fixedNow }, testNewMovementID)
	cmd := command.ReturnStockToMakerCommand{TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Quantity: 30, SourceReference: "DN-0001"}

	if err := h.Handle(t.Context(), cmd); !errors.Is(err, batch.ErrInsufficientQuarantined) {
		t.Fatalf("free stock cannot be returned: got %v, want ErrInsufficientQuarantined", err)
	}
	if err := batches.UpdateByID(t.Context(), tid, b.ID(), func(x *batch.Batch) (bool, error) {
		return true, x.ApplyMovement(batch.MovementQuarantine, 40, fixedNow, fixedNow)
	}); err != nil {
		t.Fatalf("quarantine: %v", err)
	}
	if err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatalf("return of quarantined units: %v", err)
	}
	got := batches.Batches[b.ID()]
	require.Equal(t, fixedNow.UTC(), got.CommittedAt(), "a return to the maker commits the batch")
	if got.QuantityOnHand() != 70 || got.QuantityQuarantined() != 10 {
		t.Fatalf("on hand %d quarantined %d, want 70 and 10", got.QuantityOnHand(), got.QuantityQuarantined())
	}
	cmd.Quantity = 0
	if err := h.Handle(t.Context(), cmd); !errors.Is(err, batch.ErrInvalid) {
		t.Fatalf("zero quantity: got %v, want batch.ErrInvalid", err)
	}
}
