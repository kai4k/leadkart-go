package subscribers

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// HandlerAssignRoutedLead is the CI-stable handler name of the assignment of a routed lead. DO NOT rename.
const HandlerAssignRoutedLead = "crm.subscribers.AssignRoutedLead"

// arch-test:idempotency-via-natural-key-precheck — the assignment is made only while the lead is still nobody's (checked under the
// lead's row lock), so a redelivery finds it assigned and writes nothing.

// AssignRoutedLeadSubscriber gives a lead to the member the rules chose (`crm.lead_routed.v1`).
type AssignRoutedLeadSubscriber struct {
	assign command.AssignRoutedLeadHandler
}

// NewAssignRoutedLeadSubscriber wires the subscriber.
func NewAssignRoutedLeadSubscriber(assign command.AssignRoutedLeadHandler) *AssignRoutedLeadSubscriber {
	return &AssignRoutedLeadSubscriber{assign: assign}
}

// batchOf is the batch id as the assign command carries it: empty for none.
func batchOf(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

// Handle is the typed handler for `crm.lead_routed.v1`.
func (s *AssignRoutedLeadSubscriber) Handle(ctx context.Context, evt *integrationevents.CrmLeadRoutedV1) error {
	if err := s.assign.Handle(ctx, command.AssignRoutedLeadCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), LeadID: crmlead.ID(evt.LeadID.String()), Member: evt.Member.String(), RuleIndex: evt.RuleIndex, BatchID: batchOf(evt.BatchID),
	}); err != nil {
		return fmt.Errorf("crm subscribers: assign a routed lead: %w", err)
	}
	return nil
}
