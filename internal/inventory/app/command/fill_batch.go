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

// FillBatchCommand fills the printed fields an import left missing on a batch (expiry, manufacture
// date, MRP, purchase price, manufacturer, licence): fill-only (owner Ruling 19), so a batch that
// has a different value refuses with [batch.ErrAlreadySet]; the same value again changes nothing.
type FillBatchCommand struct {
	TenantID          tenant.ID
	ActorMembershipID membership.ID
	BatchID           batch.ID
	Fill              batch.BatchFill
}

// FillBatchHandler runs the fill under the repository's transaction (TDL UpdateFn).
type FillBatchHandler struct {
	batches batch.Repository
	now     func() time.Time
}

// NewFillBatchHandler wires the handler. now is the injected clock (nil → time.Now).
func NewFillBatchHandler(batches batch.Repository, now func() time.Time) FillBatchHandler {
	if batches == nil {
		panic("command: NewFillBatchHandler batches required")
	}
	if now == nil {
		now = time.Now
	}
	return FillBatchHandler{batches: batches, now: now}
}

// Handle applies the fill. batch.ErrNotFound → 404, batch.ErrAlreadySet → 422 field_already_set,
// batch.ErrInvalid → 422 at the HTTP layer.
func (h FillBatchHandler) Handle(ctx context.Context, cmd FillBatchCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("fill_batch: tenant id required")
	}
	now := h.now()
	err := h.batches.UpdateByID(ctx, cmd.TenantID, cmd.BatchID, func(b *batch.Batch) (bool, error) {
		before := b.Version()
		if err := b.Fill(cmd.ActorMembershipID, cmd.Fill, now); err != nil {
			return false, err
		}
		return b.Version() != before, nil
	})
	if err != nil {
		return fmt.Errorf("fill batch: %w", err)
	}
	return nil
}
