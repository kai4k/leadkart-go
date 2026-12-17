package subscribers

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// HandlerLeadLostReminders is the CI-stable handler name of the lost-lead cancellation. DO NOT rename.
const HandlerLeadLostReminders = "crm.subscribers.CancelRemindersOfLostLead"

// arch-test:idempotency-via-natural-key-precheck — the command lists only PENDING reminders and cancels each under its row
// lock; a reminder already done answers a conflict that is skipped, so a redelivery cancels nothing more.

// LeadLostSubscriber ends a lost lead's follow-ups (`crm.lead_lost.v1`): every pending reminder of the lead is cancelled,
// one per transaction, kept with its reason. A converted lead keeps its reminders; reopening a lead brings none back.
type LeadLostSubscriber struct {
	cancel command.CancelLostLeadRemindersHandler
}

// NewLeadLostSubscriber wires the subscriber.
func NewLeadLostSubscriber(cancel command.CancelLostLeadRemindersHandler) *LeadLostSubscriber {
	return &LeadLostSubscriber{cancel: cancel}
}

// Handle is the typed handler for `crm.lead_lost.v1`.
func (s *LeadLostSubscriber) Handle(ctx context.Context, evt *integrationevents.CrmLeadLostV1) error {
	if _, err := s.cancel.Handle(ctx, command.CancelLostLeadRemindersCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), LeadID: crmlead.ID(evt.LeadID.String()), By: evt.LostByMembershipID.String(),
	}); err != nil {
		return fmt.Errorf("crm subscribers: cancel the reminders of a lost lead: %w", err) // retry: what was cancelled stays cancelled
	}
	return nil
}
