package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// BlockBatchCommand blocks a batch (recall) or lifts the block.
type BlockBatchCommand struct {
	TenantID          tenancy.ID
	ActorMembershipID memberid.ID
	BatchID           batch.ID
	Reason            string
}

// BlockBatchHandler runs the block or unblock under the repository's transaction, which locks the
// one batch and writes its event.
type BlockBatchHandler struct {
	batches batch.Repository
	change  func(*batch.Batch, memberid.ID, string, time.Time) error
	now     func() time.Time
}

// NewBlockBatchHandler wires the block.
func NewBlockBatchHandler(batches batch.Repository, now func() time.Time) BlockBatchHandler {
	return newBlockHandler(batches, (*batch.Batch).Block, now)
}

// NewUnblockBatchHandler wires the unblock.
func NewUnblockBatchHandler(batches batch.Repository, now func() time.Time) BlockBatchHandler {
	return newBlockHandler(batches, (*batch.Batch).Unblock, now)
}

func newBlockHandler(batches batch.Repository, change func(*batch.Batch, memberid.ID, string, time.Time) error, now func() time.Time) BlockBatchHandler {
	if batches == nil {
		panic("command: block batch handler batches required")
	}
	if now == nil {
		panic("command: block batch handler now required")
	}
	return BlockBatchHandler{batches: batches, change: change, now: now}
}

// Handle applies the change: batch.ErrNotFound, batch.ErrInvalid (no reason), batch.ErrBlocked or
// batch.ErrNotBlocked.
func (h BlockBatchHandler) Handle(ctx context.Context, cmd BlockBatchCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("block_batch: tenant id required")
	}
	now := h.now()
	err := h.batches.UpdateByID(ctx, cmd.TenantID, cmd.BatchID, func(b *batch.Batch) (bool, error) {
		if err := h.change(b, cmd.ActorMembershipID, cmd.Reason, now); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("block batch: %w", err)
	}
	return nil
}
