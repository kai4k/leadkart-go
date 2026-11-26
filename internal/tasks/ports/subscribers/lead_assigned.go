package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
)

// HandlerLeadAssigned is the CI-stable handler name for the lead-assigned subscriber.
const HandlerLeadAssigned = "tasks.subscribers.LeadAssigned"

// arch-test:idempotency-via-natural-key-precheck — the move only touches open tasks still held by
// the event's previous assignee, so a replay finds none and changes nothing.

// LeadAssignedSubscriber is the Tasks-side subscriber that turns `crm.lead_assigned.v1` envelopes
// into the move of the lead's open tasks to the new assignee (ADR 0076 W7). Each moved task
// records its own reassignment (actor and reason of the lead's reassignment), so the move is
// audited on the task as well as on the lead.
type LeadAssignedSubscriber struct {
	move command.MoveLeadWorkItemsHandler
	log  *slog.Logger
}

// NewLeadAssignedSubscriber wires the subscriber. log is required.
func NewLeadAssignedSubscriber(move command.MoveLeadWorkItemsHandler, log *slog.Logger) *LeadAssignedSubscriber {
	if log == nil {
		panic("subscribers: NewLeadAssignedSubscriber log required")
	}
	return &LeadAssignedSubscriber{move: move, log: log}
}

// Handle is the typed cqrs handler for `crm.lead_assigned.v1`. A first assignment has no previous
// assignee and moves nothing.
func (h *LeadAssignedSubscriber) Handle(ctx context.Context, evt *integrationevents.CrmLeadAssignedV1) error {
	if evt.PreviousAssignee.String() == zeroUUID {
		return nil
	}
	out, err := h.move.Handle(ctx, command.MoveLeadWorkItemsCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()),
		LeadID:   evt.LeadID.String(),
		From:     evt.PreviousAssignee.String(),
		To:       evt.AssigneeMembershipID.String(),
		By:       evt.AssignedByMembershipID.String(),
		Reason:   evt.Reason,
	})
	if err != nil {
		return fmt.Errorf("tasks subscribers: move lead work items: %w", err) // retry: the move is idempotent
	}
	if out.Moved > 0 {
		h.log.InfoContext(ctx, "tasks: open tasks followed their reassigned lead",
			"lead_id", evt.LeadID.String(), "moved", out.Moved, "tenant_id", evt.TenantIDClaim.String())
	}
	return nil
}

const zeroUUID = "00000000-0000-0000-0000-000000000000"
