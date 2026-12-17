package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// HandlerReminderLeadOwner is the CI-stable handler name of the reminders' lead-owner projection. DO NOT rename.
const HandlerReminderLeadOwner = "crm.subscribers.ReminderLeadOwner"

// arch-test:idempotency-via-natural-key-precheck — the projection writes the lead's CURRENT owner, read from the lead in the same statement, and only where it differs: a redelivered, late or reordered event writes the same value.

// ReminderLeadOwnerSubscriber keeps the owner of a lead on its pending reminders (the follow-ups worklist's read
// model, migration 20261221010009). A lead's owner changes by one event only, `crm.lead_assigned.v1`: a single
// assignment, a bulk call, a hand-over and an owner claim all raise it. One lead per message, one transaction.
type ReminderLeadOwnerSubscriber struct {
	proj command.ReminderLeadOwnerProjection
}

// NewReminderLeadOwnerSubscriber wires the subscriber.
func NewReminderLeadOwnerSubscriber(proj command.ReminderLeadOwnerProjection) *ReminderLeadOwnerSubscriber {
	return &ReminderLeadOwnerSubscriber{proj: proj}
}

// HandleLeadAssigned is the typed handler for `crm.lead_assigned.v1`.
func (s *ReminderLeadOwnerSubscriber) HandleLeadAssigned(ctx context.Context, evt *integrationevents.CrmLeadAssignedV1) error {
	if err := s.proj.ProjectLeadOwner(ctx, tenant.ID(evt.TenantIDClaim.String()), crmlead.ID(evt.LeadID.String())); err != nil {
		return fmt.Errorf("crm subscribers: project the lead owner onto its reminders: %w", err) // retry
	}
	return nil
}

// ReminderLeadOwnerHandlers returns the cqrs handler of the projection. A nil subscriber registers none.
func ReminderLeadOwnerHandlers(sub *ReminderLeadOwnerSubscriber) []cqrs.EventHandler {
	if sub == nil {
		return nil
	}
	// Replay-safe: the owner is read from the lead when the handler runs, never taken from the event.
	return []cqrs.EventHandler{messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReminderLeadOwner, sub.HandleLeadAssigned))}
}
