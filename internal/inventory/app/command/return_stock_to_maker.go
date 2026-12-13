package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// ReturnStockToMakerCommand sends units of a batch back to the manufacturer on a debit note. The units
// must already be in quarantine (Drugs Rules 65(17): a return takes set-apart stock only).
type ReturnStockToMakerCommand struct {
	TenantID          tenant.ID
	BatchID           batch.ID
	ActorMembershipID membership.ID
	Quantity          int64
	// SourceReference is the debit note number (DN-0001); the ledger row keeps it.
	SourceReference string
}

// returnStep is the one return of units to the maker: the saga's [ReturnDebitNoteGoodsHandler] runs it per batch.
type returnStep struct {
	batches       batch.Repository
	movements     stockmovement.Repository
	policy        PolicyReader
	now           func() time.Time
	newMovementID func() stockmovement.ID
}

func (h returnStep) returnBatch(ctx context.Context, cmd ReturnStockToMakerCommand) error {
	if cmd.TenantID.IsZero() || cmd.BatchID.IsZero() {
		return errors.New("return stock to maker: tenant id and batch id required")
	}
	if cmd.Quantity <= 0 {
		return fmt.Errorf("%w: quantity must be > 0 (got %d)", batch.ErrInvalid, cmd.Quantity)
	}
	w, err := saleWindow(ctx, h.policy, cmd.TenantID, h.now())
	if err != nil {
		return fmt.Errorf("return stock to maker: %w", err)
	}
	now := h.now()
	var loaded *batch.Batch
	err = h.batches.UpdateByID(ctx, cmd.TenantID, cmd.BatchID, func(b *batch.Batch) (bool, error) {
		if merr := b.ApplyMovement(batch.MovementReturnToMaker, cmd.Quantity, now, w.Today); merr != nil {
			return false, merr
		}
		loaded = b
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("return stock to maker: %w", err)
	}
	ref := cmd.SourceReference
	m, err := stockmovement.New(h.newMovementID(), stockmovement.Spec{
		BatchID: loaded.ID(), ProductID: loaded.ProductID(), TenantID: cmd.TenantID, Type: batch.MovementReturnToMaker,
		Quantity: signedQuantityForType(batch.MovementReturnToMaker, cmd.Quantity), QuantityOnHandAfter: loaded.QuantityOnHand(),
		Reason: truncateReason("returned to the manufacturer: " + cmd.SourceReference), ActorMembershipID: cmd.ActorMembershipID,
		SourceReference: &ref,
	}, now)
	if err != nil {
		return fmt.Errorf("return stock to maker: construct movement: %w", err)
	}
	if err := h.movements.Add(ctx, m); err != nil {
		return fmt.Errorf("return stock to maker: persist movement: %w", err)
	}
	return nil
}
