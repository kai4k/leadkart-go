package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/decide"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
)

type editedPolicy struct{ set func(*commercepolicy.Policy) }

func (e editedPolicy) ReadPolicy(context.Context, tenant.ID) (commercepolicy.Versioned, error) {
	v := commercepolicy.Initial()
	if e.set != nil {
		e.set(&v.Policy)
	}
	return v, nil
}

// TestPricingRules (APR-I8): the caller's own limit (by their rank tier, never above the cap), the
// company's switch and cap, and a typed rate only where the company takes one AND the caller may
// type one.
func TestPricingRules(t *testing.T) {
	t.Parallel()
	rules := func(p editedPolicy, rank *int, mayOverride bool) query.PricingRulesView {
		t.Helper()
		reads := query.NewApprovalReads(approvaltest.NewFakeRepository(), decide.New(noTeam{}, p), countingNames{asked: new([]int)})
		v, err := query.NewPricingRulesHandler(reads).Handle(t.Context(), query.PricingRulesQuery{
			TenantID: "t-1", Caller: decide.Caller{MembershipID: "m", Rank: rank}, MayOverrideRate: mayOverride,
		})
		require.NoError(t, err)
		return v
	}
	rep, lead, admin := 50, 30, 10
	capped := editedPolicy{set: func(p *commercepolicy.Policy) { p.Pricing.DiscountMaxBps = 1500 }}

	require.Equal(t, query.PricingRulesView{LimitBps: 500, DiscountEnabled: true, CapBps: 1500, RateOverrideAllowed: false}, rules(capped, &rep, false))
	require.Equal(t, query.PricingRulesView{LimitBps: 800, DiscountEnabled: true, CapBps: 1500, RateOverrideAllowed: true}, rules(capped, &lead, true))
	require.Equal(t, int32(1500), rules(capped, &admin, true).LimitBps, "the Administrator tier's limit is the cap")
	require.Equal(t, int32(500), rules(capped, nil, false).LimitBps, "no rank claim is the default tier")
	off := editedPolicy{set: func(p *commercepolicy.Policy) { p.Pricing.RateOverride, p.Pricing.DiscountEnabled = false, false }}
	v := rules(off, &lead, true)
	require.False(t, v.RateOverrideAllowed, "a company that prices from the master only takes no typed rate")
	require.False(t, v.DiscountEnabled)
}
