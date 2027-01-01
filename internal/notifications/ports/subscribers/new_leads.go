package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// HandlerNewLeads is CI-stable. DO NOT rename.
const HandlerNewLeads = "notifications.subscribers.NewLeads"

// NewLeadsSubscriber tells those who assign leads about a lead that came from outside the company.
//
// Idempotent by unique index: one notice per recipient and lead.
type NewLeadsSubscriber struct {
	create     command.CreateNotificationHandler
	recipients command.LeadAssignerResolver
	log        *slog.Logger
}

// NewNewLeadsSubscriber wires the subscriber. recipients and log are required.
func NewNewLeadsSubscriber(create command.CreateNotificationHandler, recipients command.LeadAssignerResolver, log *slog.Logger) *NewLeadsSubscriber {
	if recipients == nil || log == nil {
		panic("subscribers: NewNewLeadsSubscriber recipients and log required")
	}
	return &NewLeadsSubscriber{create: create, recipients: recipients, log: log}
}

// HandleLeadsRegistered is the typed cqrs handler for crm.leads_registered.v1. A lead typed in or
// imported is the company's own work and tells nobody.
func (h *NewLeadsSubscriber) HandleLeadsRegistered(ctx context.Context, evt *crmevents.LeadsRegisteredV1) error {
	if evt.Source != "purchased" {
		return nil
	}
	tid := tenancy.ID(evt.TenantIDClaim.String())
	people, err := h.recipients.LeadAssigners(ctx, tid)
	if err != nil {
		return fmt.Errorf("notifications new leads: recipients: %w", err)
	}
	if len(people) == 0 {
		h.log.WarnContext(ctx, "notifications: a new lead has no recipient", "tenant_id", tid.String())
		return nil
	}
	for _, item := range evt.Items {
		id := item.LeadID.String()
		for _, m := range people {
			if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
				TenantID: tid, RecipientMembershipID: m, Category: notification.CategoryNewLead,
				Title: "A new lead arrived", Body: "A lead you bought is ready to be assigned.",
				SourceModule: "crm", SourceEntityType: SourceLead, SourceEntityID: id,
				DeepLink: "/leads/" + id,
			}); err != nil {
				return fmt.Errorf("notifications new leads: %w", err)
			}
		}
	}
	return nil
}

// NewLeadsHandlers registers the new-lead notice; a lead that arrived does not un-arrive.
func NewLeadsHandlers(s *NewLeadsSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{messaging.ReplaySafe(cqrs.NewEventHandler(HandlerNewLeads, s.HandleLeadsRegistered))}
}
