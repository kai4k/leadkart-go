package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// chunkIDs parses the company and the records a chunk made, as its event names them; what names the
// records in the error.
func chunkIDs(tenantID tenant.ID, what string, ids []string) (uuid.UUID, []uuid.UUID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return uuid.Nil, nil, fmt.Errorf("tenant id: %w", err)
	}
	out := make([]uuid.UUID, 0, len(ids))
	for _, s := range ids {
		id, err := uuid.Parse(s)
		if err != nil {
			return uuid.Nil, nil, fmt.Errorf("%s %q: %w", what, s, err)
		}
		out = append(out, id)
	}
	return tid, out, nil
}

// readHeld binds the held-row reader to the kernel's chunk steps.
func readHeld(held HeldRowReader) func(ctx context.Context, tenantID string, rowID uuid.UUID) (bulkimport.HeldRowView, error) {
	return func(ctx context.Context, tenantID string, rowID uuid.UUID) (bulkimport.HeldRowView, error) {
		return held.HeldRow(ctx, tenant.ID(tenantID), rowID)
	}
}

// keyTaken is what two commits racing for one record or key raise in Purchase: the bulk contract's conflict.
func keyTaken(err error) bool {
	return errors.Is(err, supplier.ErrGSTINTaken) || errors.Is(err, supplier.ErrSourceKeyTaken) ||
		errors.Is(err, openingpayable.ErrSourceKeyTaken) || errors.Is(err, openingpayable.ErrDuplicate)
}
