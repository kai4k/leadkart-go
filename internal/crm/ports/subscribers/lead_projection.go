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

// CI-stable handler names. DO NOT rename.
const (
	HandlerLeadLastContacted           = "crm.subscribers.LeadLastContacted"
	HandlerLeadNextFollowUpSent        = "crm.subscribers.LeadNextFollowUpSent"
	HandlerLeadNextFollowUpCancelled   = "crm.subscribers.LeadNextFollowUpCancelled"
	HandlerLeadNextFollowUpReassigned  = "crm.subscribers.LeadNextFollowUpReassigned"
	HandlerLeadNextFollowUp            = "crm.subscribers.LeadNextFollowUp"
	HandlerLeadNextFollowUpRescheduled = "crm.subscribers.LeadNextFollowUpRescheduled"
	// HandlerLeadLastContactedImported consumes crm.lead_follow_ups_imported.v1. DO NOT rename.
	HandlerLeadLastContactedImported = "crm.subscribers.LeadLastContactedImported"
)

// arch-test:idempotency-via-natural-key-precheck — the last-contacted write only moves its column forward (`last_contacted_at < logged_at`) and the next follow-up is recomputed from the lead's pending reminders, never from the event: a redelivered or reordered event writes the same value.

// LeadProjectionSubscriber keeps the lead's list projections current from CRM's own events.
type LeadProjectionSubscriber struct{ proj command.LeadProjection }

// NewLeadProjectionSubscriber wires the subscriber.
func NewLeadProjectionSubscriber(proj command.LeadProjection) *LeadProjectionSubscriber {
	return &LeadProjectionSubscriber{proj: proj}
}

// HandleCallLogged is the typed handler for `crm.call_logged.v1`: the lead was contacted when the call
// was logged.
func (s *LeadProjectionSubscriber) HandleCallLogged(ctx context.Context, evt *integrationevents.CrmCallLoggedV1) error {
	if err := s.proj.SetLastContacted(ctx, tenant.ID(evt.TenantIDClaim.String()), crmlead.ID(evt.LeadID.String()), evt.OccurredAtUTC); err != nil {
		return fmt.Errorf("crm subscribers: set last contacted: %w", err) // retry
	}
	return nil
}

func (s *LeadProjectionSubscriber) recompute(ctx context.Context, tenantID uuid.UUID, leads ...uuid.UUID) error {
	for _, l := range leads {
		if l == uuid.Nil {
			continue
		}
		if err := s.proj.RecomputeNextFollowUp(ctx, tenant.ID(tenantID.String()), crmlead.ID(l.String())); err != nil {
			return fmt.Errorf("crm subscribers: recompute next follow-up: %w", err) // retry
		}
	}
	return nil
}

// HandleReminderCreated is the typed handler for `crm.reminder_created.v1`.
func (s *LeadProjectionSubscriber) HandleReminderCreated(ctx context.Context, evt *integrationevents.CrmReminderCreatedV1) error {
	return s.recompute(ctx, evt.TenantIDClaim, evt.LeadID)
}

// HandleReminderMarkedSent is the typed handler for `crm.reminder_marked_sent.v1`.
func (s *LeadProjectionSubscriber) HandleReminderMarkedSent(ctx context.Context, evt *integrationevents.CrmReminderMarkedSentV1) error {
	return s.recompute(ctx, evt.TenantIDClaim, evt.LeadID)
}

// HandleReminderCancelled is the typed handler for `crm.reminder_cancelled.v1`.
func (s *LeadProjectionSubscriber) HandleReminderCancelled(ctx context.Context, evt *integrationevents.CrmReminderCancelledV1) error {
	return s.recompute(ctx, evt.TenantIDClaim, evt.LeadID)
}

// HandleReminderReassigned is the typed handler for `crm.reminder_reassigned.v1`: a reminder that moved
// between leads (from_lead_id present) changes both.
func (s *LeadProjectionSubscriber) HandleReminderReassigned(ctx context.Context, evt *integrationevents.CrmReminderReassignedV1) error {
	return s.recompute(ctx, evt.TenantIDClaim, evt.LeadID, evt.FromLeadID)
}

// HandleReminderRescheduled is the typed handler for `crm.reminder_rescheduled.v1`: the lead's next follow-up is
// the earliest pending due time, which the reschedule moved.
func (s *LeadProjectionSubscriber) HandleReminderRescheduled(ctx context.Context, evt *integrationevents.CrmReminderRescheduledV1) error {
	return s.recompute(ctx, evt.TenantIDClaim, evt.LeadID)
}

// HandleFollowUpsImported is the typed handler for `crm.lead_follow_ups_imported.v1`: each lead a landed call touched
// was last contacted when the call happened (the column only moves forward, so an older call changes nothing).
func (s *LeadProjectionSubscriber) HandleFollowUpsImported(ctx context.Context, evt *integrationevents.FollowUpsImportedV1) error {
	for _, t := range evt.Touches {
		if err := s.proj.SetLastContacted(ctx, tenant.ID(evt.TenantIDClaim.String()), crmlead.ID(t.LeadID.String()), t.At); err != nil {
			return fmt.Errorf("crm subscribers: set last contacted of an imported call: %w", err) // retry
		}
	}
	return nil
}
