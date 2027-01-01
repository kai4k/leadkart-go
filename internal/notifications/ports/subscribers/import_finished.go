package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// HandlerImportFinished is CI-stable. DO NOT rename.
const HandlerImportFinished = "notifications.subscribers.ImportFinished"

// ImportFinishedSubscriber tells the member who ran an import that it is done.
//
// Idempotent by unique index: one notice per recipient and import.
type ImportFinishedSubscriber struct {
	create command.CreateNotificationHandler
}

// NewImportFinishedSubscriber wires the subscriber.
func NewImportFinishedSubscriber(create command.CreateNotificationHandler) *ImportFinishedSubscriber {
	return &ImportFinishedSubscriber{create: create}
}

// HandleImportFinished is the typed cqrs handler for imports.import_finished.v1. LeadKart staff's
// imports have no member to tell.
func (h *ImportFinishedSubscriber) HandleImportFinished(ctx context.Context, evt *importsevents.ImportFinishedV1) error {
	if evt.ActorMembershipID == uuid.Nil {
		return nil
	}
	id := evt.ImportID.String()
	if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), RecipientMembershipID: memberid.ID(evt.ActorMembershipID.String()),
		Category: notification.CategoryImportDone, Title: "Your import is done",
		Body:         "All rows of " + evt.FileName + " have been processed.",
		SourceModule: "imports", SourceEntityType: notification.ImportDoneSourcePrefix + evt.Kind, SourceEntityID: id,
	}); err != nil {
		return fmt.Errorf("notifications import finished: %w", err)
	}
	return nil
}

// ImportFinishedHandlers registers the import notice; a finished import does not un-finish.
func ImportFinishedHandlers(s *ImportFinishedSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{messaging.ReplaySafe(cqrs.NewEventHandler(HandlerImportFinished, s.HandleImportFinished))}
}
