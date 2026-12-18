package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"

	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// The stable cqrs names of the projection's subscribers; the router keys dead letters by them.
const (
	HandlerProjectCrmLeadPhones      = "platform.subscribers.ProjectCrmLeadPhones"
	HandlerProjectCrmLeadPhoneChange = "platform.subscribers.ProjectCrmLeadPhoneChange"
)

// arch-test:idempotency-via-upsert — [command.ProjectLeadPhonesHandler] upserts one row per (company, CRM lead): a redelivered
// event writes the same row again, and an event older than the row leaves it as it is.

// ProjectCrmLeadPhones records the number of each lead a company's CRM registered, so the marketplace can say "already in your
// CRM" (marketplace 2.9). A lead with no number has no row until one is set.
type ProjectCrmLeadPhones struct {
	cmd command.ProjectLeadPhonesHandler
}

// NewProjectCrmLeadPhones wires the subscriber.
func NewProjectCrmLeadPhones(cmd command.ProjectLeadPhonesHandler) *ProjectCrmLeadPhones {
	return &ProjectCrmLeadPhones{cmd: cmd}
}

// Handle is the typed cqrs handler for `crm.leads_registered.v1`.
func (h *ProjectCrmLeadPhones) Handle(ctx context.Context, evt *crmevents.LeadsRegisteredV1) error {
	var leads []command.LeadPhone
	for _, it := range evt.Items {
		if it.PhoneE164 == "" {
			continue
		}
		leads = append(leads, command.LeadPhone{LeadID: it.LeadID.String(), PhoneE164: it.PhoneE164})
	}
	if err := h.cmd.Handle(ctx, command.ProjectLeadPhonesCommand{TenantID: platformlead.TenantID(evt.TenantIDClaim.String()), Leads: leads, At: evt.OccurredAtUTC}); err != nil {
		return fmt.Errorf("platform subscribers: project registered lead phones: %w", err)
	}
	return nil
}

// ProjectCrmLeadPhoneChange replaces the number a CRM lead is recorded with when the lead's number changes.
type ProjectCrmLeadPhoneChange struct {
	cmd command.ProjectLeadPhonesHandler
}

// NewProjectCrmLeadPhoneChange wires the subscriber.
func NewProjectCrmLeadPhoneChange(cmd command.ProjectLeadPhonesHandler) *ProjectCrmLeadPhoneChange {
	return &ProjectCrmLeadPhoneChange{cmd: cmd}
}

// Handle is the typed cqrs handler for `crm.lead_phone_changed.v1`.
func (h *ProjectCrmLeadPhoneChange) Handle(ctx context.Context, evt *crmevents.CrmLeadPhoneChangedV1) error {
	err := h.cmd.Handle(ctx, command.ProjectLeadPhonesCommand{
		TenantID: platformlead.TenantID(evt.TenantIDClaim.String()), Leads: []command.LeadPhone{{LeadID: evt.LeadID.String(), PhoneE164: evt.PhoneE164}}, At: evt.OccurredAtUTC,
	})
	if err != nil {
		return fmt.Errorf("platform subscribers: project changed lead phone: %w", err)
	}
	return nil
}

// CrmPhoneHandlers returns the projection's cqrs handlers; a nil argument is skipped.
func CrmPhoneHandlers(registered *ProjectCrmLeadPhones, changed *ProjectCrmLeadPhoneChange) []cqrs.EventHandler {
	var handlers []cqrs.EventHandler
	if registered != nil {
		// idempotent (an upsert), so a dead letter may be replayed at any time
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerProjectCrmLeadPhones, registered.Handle)))
	}
	if changed != nil {
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerProjectCrmLeadPhoneChange, changed.Handle)))
	}
	return handlers
}
