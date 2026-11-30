package subscribers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/handover"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
)

// CI-stable handler names (messaging.md "stable handler names").
const (
	HandlerMemberHandover = "tasks.subscribers.MemberHandover"
	// HandlerMemberHandoverRetry runs a retried hand-over (identity.member_handover_requested.v1).
	HandlerMemberHandoverRetry = "tasks.subscribers.MemberHandoverRetry"
)

// arch-test:idempotency-via-natural-key-precheck — the handler moves only the open tasks the leaver still holds, a redelivered auto plan reuses the receiver of the batch's first history row, the counts are read from the batch's history, and the result row is dropped by its primary key.

// MemberHandoverSubscriber moves a deactivated member's open tasks as the plan on
// identity.membership_deactivated.v1 says (ADR 0077). An event without a plan is none of its business.
type MemberHandoverSubscriber struct {
	handler command.MemberHandoverHandler
	log     *slog.Logger
}

// NewMemberHandoverSubscriber wires the subscriber. log is required.
func NewMemberHandoverSubscriber(h command.MemberHandoverHandler, log *slog.Logger) *MemberHandoverSubscriber {
	if log == nil {
		panic("subscribers: NewMemberHandoverSubscriber log required")
	}
	return &MemberHandoverSubscriber{handler: h, log: log}
}

// Handle is the typed cqrs handler for `identity.membership_deactivated.v1`.
func (s *MemberHandoverSubscriber) Handle(ctx context.Context, evt *identityevents.MembershipDeactivatedV1) error {
	if evt.Handover == nil {
		return nil
	}
	return s.run(ctx, evt.TenantIDClaim, evt.MembershipID, *evt.Handover, evt.OccurredAtUTC)
}

// HandleRetry is the typed cqrs handler for `identity.member_handover_requested.v1`: an admin retried a
// hand-over whose tasks never reported (LVR-I4). The same job runs; what already moved stays.
func (s *MemberHandoverSubscriber) HandleRetry(ctx context.Context, evt *identityevents.MemberHandoverRequestedV1) error {
	if !evt.Wants(handover.KindTasks) {
		return nil
	}
	return s.run(ctx, evt.TenantIDClaim, evt.MembershipID, evt.Plan, evt.OccurredAtUTC)
}

func (s *MemberHandoverSubscriber) run(ctx context.Context, tenantID, leaver uuid.UUID, p identityevents.MemberHandoverPlan, at time.Time) error {
	plan, reach := p.ForKind(leaver, handover.KindTasks)
	cmd := command.MemberHandoverCommand{
		TenantID: tenant.ID(tenantID.String()), Plan: plan,
		Reach: leadscope.Input{All: reach.All, Team: reach.Team}, At: at,
	}
	if err := s.handler.Handle(ctx, cmd); err != nil {
		return fmt.Errorf("tasks subscribers: member handover: %w", err) // retry
	}
	s.log.InfoContext(ctx, "tasks: open tasks handed over", "member_id", plan.From, "handover_id", plan.ID, "tenant_id", cmd.TenantID.String())
	return nil
}
