package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadAssigner assigns a lead; [AssignLeadHandler] is the one that does.
type LeadAssigner interface {
	Handle(ctx context.Context, cmd AssignLeadCommand) (AssignLeadResult, error)
}

// AssignRoutedLeadCommand is the member the rules chose for a lead.
type AssignRoutedLeadCommand struct {
	TenantID  tenant.ID
	LeadID    crmlead.ID
	Member    string
	RuleIndex int
	// BatchID is the import the lead came with, empty for any other.
	BatchID string
}

// AssignRoutedLeadHandler gives a routed lead to the member the rules chose, if it is still nobody's: a lead a person assigned in the
// meantime, or a member who has left, is left alone (the lead stays where it is; nothing to retry). The history names the rules' author (the person who last
// saved them) as assigner and the rule in its reason (a system actor would need an ADR 0077 change).
type AssignRoutedLeadHandler struct {
	assigner LeadAssigner
	rules    distribution.Repository
}

// NewAssignRoutedLeadHandler wires the handler.
func NewAssignRoutedLeadHandler(assigner LeadAssigner, rules distribution.Repository) AssignRoutedLeadHandler {
	if assigner == nil || rules == nil {
		panic("command: NewAssignRoutedLeadHandler all dependencies required")
	}
	return AssignRoutedLeadHandler{assigner: assigner, rules: rules}
}

// Handle assigns the lead.
func (h AssignRoutedLeadHandler) Handle(ctx context.Context, cmd AssignRoutedLeadCommand) error {
	rules, err := h.rules.GetByTenant(ctx, cmd.TenantID)
	if errors.Is(err, distribution.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("assign routed lead: rules: %w", err)
	}
	reason := "distribution fallback"
	if cmd.RuleIndex >= 0 {
		reason = fmt.Sprintf("distribution rule %d", cmd.RuleIndex+1)
	}
	_, err = h.assigner.Handle(ctx, AssignLeadCommand{
		TenantID: cmd.TenantID, LeadID: cmd.LeadID, AssigneeMembershipID: cmd.Member,
		AssignedByMembershipID: rules.UpdatedByMembershipID(), Reason: reason, BatchID: cmd.BatchID, Scope: leadscope.All(), OnlyIfUnassigned: true,
	})
	switch {
	case errors.Is(err, ErrAssigneeNotEligible), errors.Is(err, ErrLeadNotFound), errors.Is(err, ErrLeadTerminal):
		return nil
	case err != nil:
		return fmt.Errorf("assign routed lead: %w", err)
	}
	return nil
}
