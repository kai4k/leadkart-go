package bridges

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// BatchProducts binds Orders' batch check (a return against an opening bill names a batch) to Inventory's batch read.
type BatchProducts struct {
	Batch inventoryquery.GetBatchHandler
}

// ProductOfBatch answers which product the company's batch is of; found is false for an id that names none.
func (b BatchProducts) ProductOfBatch(ctx context.Context, tenantID tenancy.ID, batchID string) (string, bool, error) {
	if _, err := uuid.Parse(batchID); err != nil {
		return "", false, nil
	}
	v, err := b.Batch.Handle(ctx, inventoryquery.GetBatchQuery{TenantID: tenantID, BatchID: batch.ID(batchID)})
	if errors.Is(err, batch.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the batch: %w", err)
	}
	return v.ProductID, true, nil
}
