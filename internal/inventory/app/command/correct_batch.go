package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// CorrectBatchCommand changes printed details typed wrong on a batch that has not been reserved,
// sold or returned to its maker.
type CorrectBatchCommand struct {
	TenantID          tenant.ID
	ActorMembershipID membership.ID
	BatchID           batch.ID
	Correction        batch.Correction
	Reason            string
}

// CorrectBatchHandler runs the correction under the repository's transaction, which locks the one
// batch and writes its event.
type CorrectBatchHandler struct {
	batches batch.Repository
	policy  PolicyReader
	now     func() time.Time
}

// NewCorrectBatchHandler wires the handler. policy resolves the company business day a manufacture
// date may not pass.
func NewCorrectBatchHandler(batches batch.Repository, policy PolicyReader, now func() time.Time) CorrectBatchHandler {
	if batches == nil {
		panic("command: NewCorrectBatchHandler batches required")
	}
	if now == nil {
		panic("command: NewCorrectBatchHandler now required")
	}
	return CorrectBatchHandler{batches: batches, policy: policy, now: now}
}

// Handle applies the correction. batch.ErrNotFound answers before any judgement of the values;
// then batch.ErrCommitted, batch.ErrInvalid, batch.ErrManufactureDateInFuture,
// batch.ErrNothingToCorrect and batch.ErrBatchNumberTaken.
func (h CorrectBatchHandler) Handle(ctx context.Context, cmd CorrectBatchCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("correct_batch: tenant id required")
	}
	checkMade := func() error { return nil }
	if mfg := cmd.Correction.ManufactureDate; mfg != nil {
		w, err := saleWindow(ctx, h.policy, cmd.TenantID, h.now())
		if err != nil {
			return fmt.Errorf("correct batch: resolve business day: %w", err)
		}
		checkMade = func() error { return w.CheckManufactureDate(*mfg) }
	}
	now := h.now()
	err := h.batches.UpdateByID(ctx, cmd.TenantID, cmd.BatchID, func(b *batch.Batch) (bool, error) {
		if err := b.Correct(cmd.ActorMembershipID, cmd.Correction, cmd.Reason, now); err != nil {
			return false, err
		}
		return true, checkMade()
	})
	if err != nil {
		return fmt.Errorf("correct batch: %w", err)
	}
	return nil
}
