package subscribers

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	tasksevents "github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

// CI-stable handler names (messaging.md "stable handler names").
const (
	HandlerHandoverLeadsResult = "identity.subscribers.HandoverLeadsResult"
	HandlerHandoverTasksResult = "identity.subscribers.HandoverTasksResult"
)

// arch-test:idempotency-via-natural-key-precheck — the result row's primary key is (handover, kind) and the insert is ON CONFLICT DO NOTHING, so a redelivered event writes nothing, and the completion event is only emitted by the call that stored a result.

// HandoverReader is what the completion needs to read of the handover it completes.
type HandoverReader interface {
	Latest(ctx context.Context, tenantID tenant.ID, id membership.ID) (*query.HandoverView, error)
}

// HandoverEnqueuer writes the completion event in the active unit of work.
type HandoverEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}

// HandoverResults stores what the CRM and Tasks modules report about a leaver's work (ADR 0077):
// one row per kind of work, shown on the leaver's page as the handover's status. The call that stores
// the last kind also emits identity.member_handover_completed.v1, in the same transaction, which is
// what Notifications turns into the digests.
type HandoverResults struct {
	store   command.HandoverStore
	reader  HandoverReader
	names   query.MemberNameReader
	enqueue HandoverEnqueuer
	uow     pg.UnitOfWork
	log     *slog.Logger
}

// NewHandoverResults wires the subscriber. Every argument is required.
func NewHandoverResults(store command.HandoverStore, reader HandoverReader, names query.MemberNameReader, enqueue HandoverEnqueuer, uow pg.UnitOfWork, log *slog.Logger) *HandoverResults {
	if store == nil || reader == nil || names == nil || enqueue == nil || uow == nil || log == nil {
		panic("subscribers: NewHandoverResults store, reader, names, enqueuer, unit of work and log required")
	}
	return &HandoverResults{store: store, reader: reader, names: names, enqueue: enqueue, uow: uow, log: log}
}

// HandleLeads is the typed cqrs handler for `crm.leads_handed_over.v1`.
func (h *HandoverResults) HandleLeads(ctx context.Context, evt *crmevents.CrmLeadsHandedOverV1) error {
	return h.insert(ctx, orZero(evt.FromMembershipID), command.HandoverResult{
		HandoverID: evt.HandoverID.String(), TenantID: tenant.ID(evt.TenantIDClaim.String()), Kind: command.HandoverKindLeads,
		Target: orZero(evt.TargetMembershipID), Chosen: evt.Chosen, Assigned: evt.Assigned, Remaining: evt.Remaining, At: evt.OccurredAtUTC,
	})
}

// HandleTasks is the typed cqrs handler for `tasks.work_items_handed_over.v1`.
func (h *HandoverResults) HandleTasks(ctx context.Context, evt *tasksevents.WorkItemsHandedOverV1) error {
	return h.insert(ctx, orZero(evt.FromMembershipID), command.HandoverResult{
		HandoverID: evt.HandoverID.String(), TenantID: tenant.ID(evt.TenantIDClaim.String()), Kind: command.HandoverKindTasks,
		Target: orZero(evt.TargetMembershipID), Chosen: evt.Chosen, Assigned: evt.Assigned, Remaining: evt.Remaining, At: evt.OccurredAtUTC,
	})
}

func (h *HandoverResults) insert(ctx context.Context, leaver membership.ID, r command.HandoverResult) error {
	ctx = tenancy.WithID(ctx, tenancy.ID(r.TenantID.String()))
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		stored, err := h.store.InsertResult(ctx, r)
		if err != nil || !stored {
			return err
		}
		v, err := h.reader.Latest(ctx, r.TenantID, leaver)
		if err != nil {
			return err
		}
		if v == nil || v.ID != r.HandoverID || v.Status() == query.HandoverRunning {
			return nil // the other kind has not reported yet
		}
		ev, err := h.completion(ctx, r, leaver, v)
		if err != nil {
			return err
		}
		return h.enqueue.EnqueueInTx(ctx, ev)
	})
	if err != nil {
		return fmt.Errorf("identity subscribers: store handover result: %w", err) // retry
	}
	h.log.InfoContext(ctx, "identity: handover result stored", "handover_id", r.HandoverID, "kind", r.Kind, "tenant_id", r.TenantID.String())
	return nil
}

// completion is the event that says the handover is finished: the digests' whole input.
func (h *HandoverResults) completion(ctx context.Context, r command.HandoverResult, leaver membership.ID, v *query.HandoverView) (integrationevents.MemberHandoverCompletedV1, error) {
	names, err := h.names.NamesOf(ctx, r.TenantID, []membership.ID{leaver})
	if err != nil {
		return integrationevents.MemberHandoverCompletedV1{}, fmt.Errorf("name of the leaver: %w", err)
	}
	ev := integrationevents.MemberHandoverCompletedV1{
		HandoverID: uuid.MustParse(v.ID), TenantIDClaim: uuid.MustParse(r.TenantID.String()), MembershipID: uuid.MustParse(leaver.String()),
		RequestedBy: asUUID(v.RequestedBy), LeadMembershipID: asUUID(v.Lead), ReportsTo: asUUID(v.ReportsTo),
		RequestsWaiting: v.RequestsWaiting, OccurredAtUTC: r.At.UTC(),
	}
	if len(names) > 0 {
		ev.MemberName = names[0].DisplayName
	}
	for _, id := range v.MovedReports {
		ev.MovedReports = append(ev.MovedReports, asUUID(id))
	}
	for _, res := range slices.SortedFunc(slices.Values(v.Results), func(a, b query.HandoverResultView) int { return cmp.Compare(a.Kind, b.Kind) }) {
		ev.Work = append(ev.Work, integrationevents.MemberHandoverWork{
			Kind: res.Kind, TargetMembershipID: asUUID(res.Target), Chosen: res.Chosen, Assigned: res.Assigned, Remaining: res.Remaining,
		})
	}
	return ev, nil
}

func asUUID(id membership.ID) uuid.UUID {
	if id.IsZero() {
		return uuid.Nil
	}
	return uuid.MustParse(id.String())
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
