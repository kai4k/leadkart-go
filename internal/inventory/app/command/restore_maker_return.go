package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
)

// RestoreMakerReturnCommand is Purchase's word that a debit note was cancelled: what its return sent to the
// maker comes back.
type RestoreMakerReturnCommand struct {
	TenantID tenancy.ID
	NoteID   uuid.UUID
	// Reference is the debit note number: the ledger rows keep it.
	Reference string
	Actor     memberid.ID
	Returns   []BatchQuantity
}

// RestoreMakerReturnHandler takes the returned units back into their batches, quarantined: they were set apart
// when they left, and a person releases or writes them off. Nothing is refused and nothing is answered.
//
// Idempotent by dedup-ledger: the request id is derived from the note id (the id itself names the return) and
// kept in inventory.stock_requests in the same transaction as the movements.
type RestoreMakerReturnHandler struct {
	uow           pg.TenantUnitOfWork
	requests      stockrequest.Repository
	batches       batch.Repository
	movements     stockmovement.Repository
	now           func() time.Time
	newMovementID func() stockmovement.ID
}

// NewRestoreMakerReturnHandler wires the handler. Every argument is required.
func NewRestoreMakerReturnHandler(uow pg.TenantUnitOfWork, requests stockrequest.Repository, batches batch.Repository, movements stockmovement.Repository, now func() time.Time, newMovementID func() stockmovement.ID) RestoreMakerReturnHandler {
	if uow == nil || requests == nil || batches == nil || movements == nil || now == nil || newMovementID == nil {
		panic("command: NewRestoreMakerReturnHandler requires every dependency")
	}
	return RestoreMakerReturnHandler{uow: uow, requests: requests, batches: batches, movements: movements, now: now, newMovementID: newMovementID}
}

// Handle takes the units back once per debit note.
func (h RestoreMakerReturnHandler) Handle(ctx context.Context, cmd RestoreMakerReturnCommand) error {
	// Batches are locked in id order, so two multi-batch requests cannot deadlock.
	returns := slices.SortedStableFunc(slices.Values(cmd.Returns), func(a, b BatchQuantity) int { return cmp.Compare(a.BatchID, b.BatchID) })
	return h.uow.WithinTenantTx(ctx, cmd.TenantID, func(ctx context.Context) error {
		id := stockrequest.ID(idempotency.DerivedID(string(stockrequest.KindMakerReturnReversal), cmd.NoteID.String()))
		_, err := h.requests.GetByID(ctx, cmd.TenantID, id)
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, stockrequest.ErrNotFound):
			return fmt.Errorf("restore maker return: read the ledger: %w", err)
		}
		for _, r := range returns {
			if err := h.restore(ctx, cmd, r); err != nil {
				return err
			}
		}
		row, err := stockrequest.NewDone(id, cmd.TenantID, stockrequest.KindMakerReturnReversal, cmd.NoteID.String(), []byte("{}"), cmd.Actor, h.now())
		if err != nil {
			return fmt.Errorf("restore maker return: %w", err)
		}
		if err := h.requests.Add(ctx, row); err != nil {
			return fmt.Errorf("restore maker return: record the request: %w", err)
		}
		return nil
	})
}

func (h RestoreMakerReturnHandler) restore(ctx context.Context, cmd RestoreMakerReturnCommand, r BatchQuantity) error {
	now := h.now()
	var loaded *batch.Batch
	err := h.batches.UpdateByID(ctx, cmd.TenantID, r.BatchID, func(b *batch.Batch) (bool, error) {
		loaded = b
		return true, b.ApplyMovement(batch.MovementMakerReturnReversal, r.Quantity, now, now)
	})
	if err != nil {
		return fmt.Errorf("restore maker return: batch %s: %w", r.BatchID, err)
	}
	ref := cmd.Reference
	m, err := stockmovement.New(h.newMovementID(), stockmovement.Spec{
		BatchID: loaded.ID(), ProductID: loaded.ProductID(), TenantID: cmd.TenantID, Type: batch.MovementMakerReturnReversal,
		Quantity: r.Quantity, QuantityOnHandAfter: loaded.QuantityOnHand(),
		Reason:            truncateReason("debit note " + cmd.Reference + " cancelled"),
		ActorMembershipID: cmd.Actor, SourceReference: &ref,
	}, now)
	if err != nil {
		return fmt.Errorf("restore maker return: construct movement: %w", err)
	}
	if err := h.movements.Add(ctx, m); err != nil {
		return fmt.Errorf("restore maker return: persist movement: %w", err)
	}
	return nil
}
