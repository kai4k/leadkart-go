package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// CI-stable handler names (messaging.md "stable handler names").
const (
	HandlerMembershipDeactivatedCustody = "crm.subscribers.MembershipDeactivatedCustody"
	HandlerMembershipReactivatedCustody = "crm.subscribers.MembershipReactivatedCustody"
)

// arch-test:idempotency-via-natural-key-precheck — the refresh reads the member's CURRENT status and manager from the directory and writes that answer, so a redelivered or reordered event writes the same value and changes nothing.

// MembershipCustodySubscriber keeps the reminder custody projection current when a member leaves or
// returns (ADR 0076 L4, review G4 final I-4): the reminders a leaver holds reach their manager at
// once, so the Home read needs no fallback walk. The hourly sweep stays as the repair for what no
// membership event announces.
type MembershipCustodySubscriber struct {
	refresh jobs.CustodyRefresher
	log     *slog.Logger
}

// NewMembershipCustodySubscriber wires the subscriber. log is required.
func NewMembershipCustodySubscriber(refresh jobs.CustodyRefresher, log *slog.Logger) *MembershipCustodySubscriber {
	if log == nil {
		panic("subscribers: NewMembershipCustodySubscriber log required")
	}
	return &MembershipCustodySubscriber{refresh: refresh, log: log}
}

// HandleDeactivated is the typed cqrs handler for `identity.membership_deactivated.v1`.
func (s *MembershipCustodySubscriber) HandleDeactivated(ctx context.Context, evt *identityevents.MembershipDeactivatedV1) error {
	return s.run(ctx, tenant.ID(evt.TenantIDClaim.String()), evt.MembershipID.String())
}

// HandleReactivated is the typed cqrs handler for `identity.membership_reactivated.v1`.
func (s *MembershipCustodySubscriber) HandleReactivated(ctx context.Context, evt *identityevents.MembershipReactivatedV1) error {
	return s.run(ctx, tenant.ID(evt.TenantIDClaim.String()), evt.MembershipID.String())
}

func (s *MembershipCustodySubscriber) run(ctx context.Context, tenantID tenant.ID, memberID string) error {
	n, err := s.refresh.Refresh(ctx, tenantID, memberID)
	if err != nil {
		return fmt.Errorf("crm subscribers: refresh reminder custody: %w", err) // retry
	}
	if n > 0 {
		s.log.InfoContext(ctx, "crm: reminder custody refreshed", "member_id", memberID, "tenant_id", tenantID.String(), "reminders", n)
	}
	return nil
}
