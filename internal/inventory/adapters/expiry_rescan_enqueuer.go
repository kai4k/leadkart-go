package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/jobs"
	inventoryjobs "github.com/leadkart/leadkart-go/internal/inventory/app/jobs"
)

// ExpiryRescanEnqueuer enqueues the per-tenant expiry rescan on the River client. The client exists only
// after the subscribers that use this are built, so the host binds it once it has built the client (and
// before the router runs).
type ExpiryRescanEnqueuer struct {
	client *jobs.Client
}

// NewExpiryRescanEnqueuer returns an enqueuer with no client yet.
func NewExpiryRescanEnqueuer() *ExpiryRescanEnqueuer { return &ExpiryRescanEnqueuer{} }

// Bind gives the enqueuer the River client.
func (e *ExpiryRescanEnqueuer) Bind(client *jobs.Client) { e.client = client }

// EnqueueExpiryRescan enqueues the rescan of one tenant's expiry alerts.
func (e *ExpiryRescanEnqueuer) EnqueueExpiryRescan(ctx context.Context, tenantID uuid.UUID) error {
	if e.client == nil {
		return errors.New("river client not ready")
	}
	if _, err := e.client.Insert(ctx, inventoryjobs.ExpiryRescanJob{TenantID: tenantID.String()}, nil); err != nil {
		return fmt.Errorf("insert expiry rescan job: %w", err)
	}
	return nil
}
