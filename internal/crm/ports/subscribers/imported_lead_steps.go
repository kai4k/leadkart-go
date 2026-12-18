package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// HandlerImportedLeadSteps is the CI-stable handler name of the imported leads' next steps. DO NOT rename.
const HandlerImportedLeadSteps = "crm.subscribers.ImportedLeadSteps"

// arch-test:idempotency-via-natural-key-precheck — each lead's note is keyed by its import and source key and its reminder by an id
// derived from the lead and the due instant, and the lead forgets its step last; a redelivery finds the note and the
// reminder there and writes nothing twice.

// ImportedLeadStepsSubscriber turns the next step of each lead a leads import landed (`crm.leads_imported.v1`) into the
// lead's note and one reminder.
type ImportedLeadStepsSubscriber struct {
	apply command.ApplyImportedLeadStepsHandler
}

// NewImportedLeadStepsSubscriber wires the subscriber.
func NewImportedLeadStepsSubscriber(apply command.ApplyImportedLeadStepsHandler) *ImportedLeadStepsSubscriber {
	return &ImportedLeadStepsSubscriber{apply: apply}
}

// Handle is the typed handler for `crm.leads_imported.v1`.
func (s *ImportedLeadStepsSubscriber) Handle(ctx context.Context, evt *integrationevents.LeadsImportedV1) error {
	if len(evt.LeadIDs) == 0 {
		return nil
	}
	if err := checkOwnerEnvelope(ctx, "imported lead steps", evt.TenantIDClaim); err != nil {
		return err
	}
	if err := s.apply.Handle(ctx, command.ApplyImportedLeadStepsCommand{TenantID: tenant.ID(evt.TenantIDClaim.String()), LeadIDs: evt.LeadIDs}); err != nil {
		return fmt.Errorf("crm subscribers: imported lead steps: %w", err)
	}
	return nil
}

// HandlerImportedLeadStepsOnOwner is the CI-stable handler name of the next steps an owner given later files. DO NOT rename.
const HandlerImportedLeadStepsOnOwner = "crm.subscribers.ImportedLeadStepsOnOwner"

// HandleAssigned is the typed handler for `crm.lead_assigned.v1`: a lead given to the member its import named as owner
// ([crmlead.ReasonImportOwner]) files the next step its row carried, which a staff import (no importing member) left on
// the lead. Any other assignment changes nothing. Replay-safe as [ImportedLeadStepsSubscriber.Handle] is.
func (s *ImportedLeadStepsSubscriber) HandleAssigned(ctx context.Context, evt *integrationevents.CrmLeadAssignedV1) error {
	if evt.Reason != crmlead.ReasonImportOwner {
		return nil
	}
	if err := checkOwnerEnvelope(ctx, "imported lead steps (owner)", evt.TenantIDClaim); err != nil {
		return err
	}
	if err := s.apply.Handle(ctx, command.ApplyImportedLeadStepsCommand{TenantID: tenant.ID(evt.TenantIDClaim.String()), LeadIDs: []uuid.UUID{evt.LeadID}}); err != nil {
		return fmt.Errorf("crm subscribers: imported lead steps (owner): %w", err)
	}
	return nil
}

// ImportedLeadStepsHandlers returns the cqrs handler of the imported leads' next steps. A nil subscriber registers none.
func ImportedLeadStepsHandlers(sub *ImportedLeadStepsSubscriber) []cqrs.EventHandler {
	if sub == nil {
		return nil
	}
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerImportedLeadSteps, sub.Handle)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerImportedLeadStepsOnOwner, sub.HandleAssigned)),
	}
}
