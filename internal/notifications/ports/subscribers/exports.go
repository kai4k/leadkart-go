package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	exportsevents "github.com/leadkart/leadkart-go/internal/exports/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// The CI-stable handler names.
const (
	HandlerExportReady  = "notifications.subscribers.ExportReady"
	HandlerExportFailed = "notifications.subscribers.ExportFailed"
)

// arch-test:idempotency-via-dedup-window — each notice routes through CreateNotification →
// repository.Add, whose time-windowed dedup probe (recipient, category, source module/type/id)
// suppresses a re-delivered event; an export becomes ready or fails once, so its id is the source id.

// ExportSubscriber tells the member who asked for an export that it is ready or failed, nobody else.
type ExportSubscriber struct {
	create command.CreateNotificationHandler
}

// NewExportSubscriber wires the subscriber.
func NewExportSubscriber(create command.CreateNotificationHandler) *ExportSubscriber {
	return &ExportSubscriber{create: create}
}

// HandleReady is the typed cqrs handler for exports.export_ready.v1.
func (h *ExportSubscriber) HandleReady(ctx context.Context, evt *exportsevents.ExportReadyV1) error {
	return h.tell(ctx, evt.TenantIDClaim, evt.MembershipID, evt.ExportID, "Your "+evt.Name+" export is ready")
}

// HandleFailed is the typed cqrs handler for exports.export_failed.v1.
func (h *ExportSubscriber) HandleFailed(ctx context.Context, evt *exportsevents.ExportFailedV1) error {
	return h.tell(ctx, evt.TenantIDClaim, evt.MembershipID, evt.ExportID, "Your "+evt.Name+" export failed")
}

func (h *ExportSubscriber) tell(ctx context.Context, tenantID, membershipID, exportID uuid.UUID, title string) error {
	if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
		TenantID:              tenancy.ID(tenantID.String()),
		RecipientMembershipID: memberid.ID(membershipID.String()),
		Category:              notification.CategoryExport,
		Title:                 title,
		SourceModule:          "exports",
		SourceEntityType:      SourceExport,
		SourceEntityID:        exportID.String(),
	}); err != nil {
		return fmt.Errorf("notifications export: %w", err)
	}
	return nil
}

// ExportHandlers registers the export notices. Replay-safe: each says a fact happened; a late
// "ready" opens an export that says for itself that it has expired.
func ExportHandlers(s *ExportSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerExportReady, s.HandleReady)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerExportFailed, s.HandleFailed)),
	}
}
