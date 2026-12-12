package command

import (
	"context"
	"fmt"
	"time"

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
