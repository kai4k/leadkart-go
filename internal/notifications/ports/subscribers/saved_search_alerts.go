package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// HandlerSavedSearchAlerts is CI-stable. DO NOT rename.
const HandlerSavedSearchAlerts = "notifications.subscribers.SavedSearchAlerts"

// SavedSearchAlertSubscriber tells a member that a new marketplace lead matches a search they saved.
//
// Idempotent by unique index: one notice per member and lead, however many searches match.
type SavedSearchAlertSubscriber struct {
	create  command.CreateNotificationHandler
	matches command.SavedSearchMatcher
}

// NewSavedSearchAlertSubscriber wires the subscriber. matches is required.
func NewSavedSearchAlertSubscriber(create command.CreateNotificationHandler, matches command.SavedSearchMatcher) *SavedSearchAlertSubscriber {
	if matches == nil {
		panic("subscribers: NewSavedSearchAlertSubscriber matches required")
	}
	return &SavedSearchAlertSubscriber{create: create, matches: matches}
}

// HandleLeadVerified is the typed cqrs handler for platform.lead_verified.v1.
func (h *SavedSearchAlertSubscriber) HandleLeadVerified(ctx context.Context, evt *platformevents.LeadVerifiedV1) error {
	matches, err := h.matches.SavedSearchMatches(ctx, evt.PlatformLeadID)
	if err != nil {
		return fmt.Errorf("notifications saved search alerts: matches: %w", err)
	}
	for _, m := range matches {
		if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
			TenantID: m.TenantID, RecipientMembershipID: m.Member, Category: notification.CategoryNewLead,
			Title: "A new lead matches your search", Body: fmt.Sprintf("A new marketplace lead matches %q.", m.Search),
			SourceModule: "platform", SourceEntityType: notification.TargetMarketplaceLead, SourceEntityID: evt.PlatformLeadID,
			DeepLink: "/marketplace/browse/" + evt.PlatformLeadID,
		}); err != nil {
			return fmt.Errorf("notifications saved search alerts: %w", err)
		}
	}
	return nil
}

// SavedSearchAlertHandlers registers the saved-search notice; a verified lead does not un-verify.
func SavedSearchAlertHandlers(s *SavedSearchAlertSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{messaging.ReplaySafe(cqrs.NewEventHandler(HandlerSavedSearchAlerts, s.HandleLeadVerified))}
}
