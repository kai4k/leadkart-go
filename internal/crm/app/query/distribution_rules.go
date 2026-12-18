package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// DistributionRuleView is one rule as the client reads it; a rule's rotation position is never in it.
type DistributionRuleView struct {
	Kind            string
	PincodePrefixes []string
	Districts       []string
	States          []string
	Members         []string
}

// DistributionRulesView is a company's rules. A company that never wrote any has an empty set (no rules, no cap, no fallback, no
// first-call reminder) at version 0.
type DistributionRulesView struct {
	Rules                []DistributionRuleView
	CapOpenLeads         *int
	FallbackMembershipID string
	FirstCallHours       *int
	Version              int64
	UpdatedAt            time.Time
	UpdatedBy            string
}

// DistributionRulesLoader loads a company's rules.
type DistributionRulesLoader interface {
	GetByTenant(ctx context.Context, tenantID tenant.ID) (*distribution.Rules, error)
}

// GetDistributionRulesQuery names the company.
type GetDistributionRulesQuery struct{ TenantID tenant.ID }

// GetDistributionRulesHandler reads a company's rules: the answer of the GET and of the PUT.
type GetDistributionRulesHandler struct{ rules DistributionRulesLoader }

// NewGetDistributionRulesHandler wires the handler.
func NewGetDistributionRulesHandler(rules DistributionRulesLoader) GetDistributionRulesHandler {
	if rules == nil {
		panic("query: NewGetDistributionRulesHandler rules required")
	}
	return GetDistributionRulesHandler{rules: rules}
}

// Handle answers the rules.
func (h GetDistributionRulesHandler) Handle(ctx context.Context, q GetDistributionRulesQuery) (DistributionRulesView, error) {
	r, err := h.rules.GetByTenant(ctx, q.TenantID)
	if errors.Is(err, distribution.ErrNotFound) {
		return DistributionRulesView{Rules: []DistributionRuleView{}}, nil
	}
	if err != nil {
		return DistributionRulesView{}, fmt.Errorf("get distribution rules: %w", err)
	}
	out := DistributionRulesView{
		Rules: make([]DistributionRuleView, 0, len(r.Items())), CapOpenLeads: r.CapOpenLeads(), FallbackMembershipID: r.FallbackMembershipID(),
		FirstCallHours: r.FirstCallHours(), Version: r.Version(), UpdatedAt: r.UpdatedAt(), UpdatedBy: r.UpdatedByMembershipID(),
	}
	for _, rule := range r.Items() {
		out.Rules = append(out.Rules, DistributionRuleView{
			Kind: string(rule.Kind), PincodePrefixes: nonNil(rule.Match.PincodePrefixes), Districts: nonNil(rule.Match.Districts),
			States: nonNil(rule.Match.States), Members: nonNil(rule.Members),
		})
	}
	return out, nil
}

func nonNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
