package command

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// PolicyReader reads Inventory's replica of the company commerce policy (ADR 0070): the company lists
// and the expiry rule every handler of this package judges with. The pg adapter implements it; it
// reads through the transaction on ctx when there is one, so a handler holding a row lock reads the
// rule without a second pooled connection.
type PolicyReader interface {
	ReadPolicy(ctx context.Context, tenantID tenant.ID) (commercepolicy.Versioned, error)
}

// saleWindow is the company's expiry rule at now: the policy read through p, resolved by the domain's
// own [batch.SaleWindowFrom].
func saleWindow(ctx context.Context, p PolicyReader, tenantID tenant.ID, now time.Time) (batch.SaleWindow, error) {
	v, err := p.ReadPolicy(ctx, tenantID)
	if err != nil {
		return batch.SaleWindow{}, fmt.Errorf("read the company policy: %w", err)
	}
	return batch.SaleWindowFrom(v.Policy, now), nil
}

// HeldRowReader reads one held row of the company's Import inbox: its import, kind, key, payload (the
// row as sent, or as last edited), version and whether it is still open. The composition root binds it
// to the imports module's query (a read only: the retry never writes the inbox, the chunk event does).
// A missing row is [ErrInboxRowNotFound].
type HeldRowReader interface {
	HeldRow(ctx context.Context, tenantID tenant.ID, rowID uuid.UUID) (bulkimport.HeldRowView, error)
}

// ReleasedRowsRetrier lands the held rows the cascade released as one retry chunk of their import: a
// catalogue kind's import handler ([ImportProductsHandler], [ImportBatchesHandler]).
type ReleasedRowsRetrier interface {
	RetryReleased(ctx context.Context, cmd RetryReleasedCommand) (bulkimport.LandingResult, error)
}
