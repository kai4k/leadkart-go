// Package subscribers holds the exports module's event handlers.
package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	"github.com/leadkart/leadkart-go/internal/exports/integrationevents"
)

// HandlerExportRequested queues the build of a new export.
const HandlerExportRequested = "exports.subscribers.export_requested" // CI-stable

// ExportRequestedSubscriber queues the job of each request.
type ExportRequestedSubscriber struct {
	builds jobs.BuildEnqueuer
}

// NewExportRequestedSubscriber wires the subscriber.
func NewExportRequestedSubscriber(builds jobs.BuildEnqueuer) *ExportRequestedSubscriber {
	if builds == nil {
		panic("subscribers: NewExportRequestedSubscriber builds required")
	}
	return &ExportRequestedSubscriber{builds: builds}
}

// Handle queues the build.
//
// arch-test:idempotency-via-natural-key-precheck — the job is unique by export id, and only a pending request is built.
func (s *ExportRequestedSubscriber) Handle(ctx context.Context, evt *integrationevents.ExportRequestedV1) error {
	if tenantID, ok := tenancy.FromContext(ctx); !ok || tenantID.String() != evt.TenantIDClaim.String() {
		return messaging.NonRetryable(fmt.Errorf("%s: tenant of the message and the event differ", HandlerExportRequested))
	}
	if err := s.builds.EnqueueBuild(ctx, evt.TenantIDClaim, evt.ExportID); err != nil {
		return fmt.Errorf("%s: %w", HandlerExportRequested, err)
	}
	return nil
}

// Handlers is what the worker registers on the router. A late delivery is safe.
func Handlers(requested *ExportRequestedSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerExportRequested, requested.Handle)),
	}
}
