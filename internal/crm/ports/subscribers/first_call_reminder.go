package subscribers

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// HandlerFirstCallReminder is the CI-stable handler name of the first-call reminder. DO NOT rename.
const HandlerFirstCallReminder = "crm.subscribers.FirstCallReminder"

// arch-test:idempotency-via-natural-key-precheck — the reminder's id is derived from the lead and the assignment it follows, so a
// redelivery meets its primary key.

// FirstCallReminderSubscriber raises the reminder to call a newly assigned lead (`crm.lead_assigned.v1`), when the company set
// first-call hours.
type FirstCallReminderSubscriber struct {
	create command.CreateFirstCallReminderHandler
}

// NewFirstCallReminderSubscriber wires the subscriber.
func NewFirstCallReminderSubscriber(create command.CreateFirstCallReminderHandler) *FirstCallReminderSubscriber {
	return &FirstCallReminderSubscriber{create: create}
}

// Handle is the typed handler for `crm.lead_assigned.v1`.
func (s *FirstCallReminderSubscriber) Handle(ctx context.Context, evt *integrationevents.CrmLeadAssignedV1) error {
	if err := s.create.Handle(ctx, command.CreateFirstCallReminderCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), LeadID: crmlead.ID(evt.LeadID.String()), Assignee: evt.AssigneeMembershipID.String(),
		AssignmentVersion: evt.AssignmentVersion, AssignedAt: evt.OccurredAt(),
	}); err != nil {
		return fmt.Errorf("crm subscribers: first-call reminder: %w", err)
	}
	return nil
}
