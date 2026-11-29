package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// HandlerMemberHandover is the CI-stable handler name (messaging.md "stable handler names").
const HandlerMemberHandover = "crm.subscribers.MemberHandover"

// arch-test:idempotency-via-natural-key-precheck — the handler moves only the leads the leaver still holds, so a redelivered event finds nothing left to move and the result row is dropped by its primary key.

// MemberHandoverSubscriber moves a deactivated member's leads as the plan on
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
	p := evt.Handover
	if p == nil {
		return nil
	}
	cmd := command.MemberHandoverCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), HandoverID: p.HandoverID,
		FromMember: evt.MembershipID.String(), To: p.To, Target: idOrEmpty(p.TargetMembershipID),
		Candidates: strs(p.LeadCandidates), Reason: p.Reason, At: evt.OccurredAtUTC,
	}
	if p.RequestedBy != uuid.Nil {
		cmd.RequestedBy = p.RequestedBy.String()
	}
	if p.OperatorPersonID != uuid.Nil {
		cmd.OperatorPersonID = p.OperatorPersonID.String()
	}
	if err := s.handler.Handle(ctx, cmd); err != nil {
		return fmt.Errorf("crm subscribers: member handover: %w", err) // retry
	}
	s.log.InfoContext(ctx, "crm: leads handed over", "member_id", cmd.FromMember, "handover_id", p.HandoverID.String(), "tenant_id", cmd.TenantID.String())
	return nil
}

// idOrEmpty is the id as a string; "" for the nil UUID (no such member).
func idOrEmpty(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

func strs(in []uuid.UUID) []string {
	out := make([]string, 0, len(in))
	for _, id := range in {
		out = append(out, id.String())
	}
	return out
}
