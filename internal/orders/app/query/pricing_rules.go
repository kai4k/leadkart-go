package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// PricingRulesQuery asks what the caller may do when they price a quotation line.
type PricingRulesQuery struct {
	TenantID tenant.ID
	Caller   approval.Caller
	// MayOverrideRate is whether the caller holds orders.quotations.override_rate.
	MayOverrideRate bool
}

// PricingRulesView is the caller's own pricing rules (APR-I8): enough for the quote editor to show
// each line's discount against the caller's limit before anything is saved, and to offer a typed
// rate only where it will be taken. It names the caller's own limit and the company's switch and
// cap, which every quotation read and every refusal already tell them; never another tier's limit.
type PricingRulesView struct {
	// LimitBps is the largest line discount the caller may convert without an approval.
	LimitBps int32
	// DiscountEnabled is the company's discount switch (pricing.discount_enabled).
	DiscountEnabled bool
	// CapBps is the company's cap no approval lifts (pricing.discount_max_bps).
	CapBps int32
	// RateOverrideAllowed is whether a typed rate is taken from this caller: the company allows one
	// (pricing.rate_override) and the caller holds orders.quotations.override_rate.
	RateOverrideAllowed bool
}

// PricingRulesHandler serves GET /orders/quotations/pricing-rules.
type PricingRulesHandler struct{ reads ApprovalReads }

// NewPricingRulesHandler wires the handler over the approval reads' policy.
func NewPricingRulesHandler(reads ApprovalReads) PricingRulesHandler {
	return PricingRulesHandler{reads: reads}
}

// Handle answers the caller's rules from Orders' replica of the commerce policy.
func (h PricingRulesHandler) Handle(ctx context.Context, q PricingRulesQuery) (PricingRulesView, error) {
	p, err := h.reads.policy(ctx, q.TenantID)
	if err != nil {
		return PricingRulesView{}, fmt.Errorf("orders pricing_rules: %w", err)
	}
	capBps := min(max(p.Pricing.DiscountMaxBps, 0), quotation.FullDiscountBps)
	// policy-reads: approvals.discount_limit_bps.default approvals.discount_limit_bps.team_lead approvals.discount_limit_bps.manager approvals.discount_limit_bps.senior_manager pricing.discount_enabled pricing.discount_max_bps pricing.rate_override
	return PricingRulesView{
		LimitBps:            int32(min(p.DiscountLimitBps(q.Caller.Rank), quotation.FullDiscountBps)), //nolint:gosec // bounded above
		DiscountEnabled:     p.Pricing.DiscountEnabled,
		CapBps:              int32(capBps), //nolint:gosec // bounded above
		RateOverrideAllowed: p.Pricing.RateOverride && q.MayOverrideRate,
	}, nil
}
