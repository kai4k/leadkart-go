package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	tasksevents "github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

// CI-stable handler names (messaging.md "stable handler names").
const (
	HandlerHandoverLeadsResult = "identity.subscribers.HandoverLeadsResult"
	HandlerHandoverTasksResult = "identity.subscribers.HandoverTasksResult"
)

// arch-test:idempotency-via-natural-key-precheck — the result row's primary key is (handover, kind) and the insert is ON CONFLICT DO NOTHING, so a redelivered event writes nothing.

// HandoverResults stores what the CRM and Tasks modules report about a leaver's work (ADR 0077):
// one row per kind of work, shown on the leaver's page as the handover's status.
type HandoverResults struct {
	store command.HandoverStore
	log   *slog.Logger
}

// NewHandoverResults wires the subscriber. store and log are required.
func NewHandoverResults(store command.HandoverStore, log *slog.Logger) *HandoverResults {
	if store == nil || log == nil {
		panic("subscribers: NewHandoverResults store and log required")
	}
	return &HandoverResults{store: store, log: log}
}

// HandleLeads is the typed cqrs handler for `crm.leads_handed_over.v1`.
func (h *HandoverResults) HandleLeads(ctx context.Context, evt *integrationevents.CrmLeadsHandedOverV1) error {
	return h.insert(ctx, command.HandoverResult{
		HandoverID: evt.HandoverID.String(), TenantID: tenant.ID(evt.TenantIDClaim.String()), Kind: command.HandoverKindLeads,
		Target: orZero(evt.TargetMembershipID), Chosen: evt.Chosen, Assigned: evt.Assigned, Remaining: evt.Remaining, At: evt.OccurredAtUTC,
	})
}

// HandleTasks is the typed cqrs handler for `tasks.work_items_handed_over.v1`.
func (h *HandoverResults) HandleTasks(ctx context.Context, evt *tasksevents.WorkItemsHandedOverV1) error {
	return h.insert(ctx, command.HandoverResult{
		HandoverID: evt.HandoverID.String(), TenantID: tenant.ID(evt.TenantIDClaim.String()), Kind: command.HandoverKindTasks,
		Target: orZero(evt.TargetMembershipID), Chosen: evt.Chosen, Assigned: evt.Assigned, Remaining: evt.Remaining, At: evt.OccurredAtUTC,
	})
}

func (h *HandoverResults) insert(ctx context.Context, r command.HandoverResult) error {
	if err := h.store.InsertResult(ctx, r); err != nil {
		return fmt.Errorf("identity subscribers: store handover result: %w", err) // retry
	}
	h.log.InfoContext(ctx, "identity: handover result stored", "handover_id", r.HandoverID, "kind", r.Kind, "tenant_id", r.TenantID.String())
	return nil
}

func orZero(id uuid.UUID) membership.ID {
	if id == uuid.Nil {
		return ""
	}
	return membership.ID(id.String())
}

// HandoverResultHandlers returns the cqrs handlers of [HandoverResults]; nil skips them.
func HandoverResultHandlers(h *HandoverResults) []cqrs.EventHandler {
	if h == nil {
		return nil
	}
	return []cqrs.EventHandler{
		cqrs.NewEventHandler(HandlerHandoverLeadsResult, h.HandleLeads),
		cqrs.NewEventHandler(HandlerHandoverTasksResult, h.HandleTasks),
	}
}
