package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/jobs"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
)

// BuildEnqueuer puts a build on the River client, which the host binds once it has built it (before
// the router runs).
type BuildEnqueuer struct {
	client *jobs.Client
}

// NewBuildEnqueuer returns an enqueuer with no client yet.
func NewBuildEnqueuer() *BuildEnqueuer { return &BuildEnqueuer{} }

// Bind gives the enqueuer the River client.
func (e *BuildEnqueuer) Bind(client *jobs.Client) { e.client = client }

// EnqueueBuild enqueues the build of one export; a second ask for the same export adds nothing.
func (e *BuildEnqueuer) EnqueueBuild(ctx context.Context, tenantID, exportID uuid.UUID) error {
	if e.client == nil {
		return errors.New("river client not ready")
	}
	args := exportsjobs.BuildJob{TenantID: tenantID.String(), RequestID: exportID.String()}
	if _, err := e.client.Insert(ctx, args, nil); err != nil {
		return fmt.Errorf("insert export build job: %w", err)
	}
	return nil
}
