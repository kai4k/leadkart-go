package commercepolicy_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
)

func intPtr(v int) *int { return &v }

var approvalsNow = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

// TestApprovals_LimitsFollowTheRankTier: a caller's limit is their rank tier's, per company (owner
// pick 1a). Owner and Administrator tier get the company cap for a discount and no write-off limit.
func TestApprovals_LimitsFollowTheRankTier(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default()
	cases := []struct {
		name         string
		rank         *int
		wantDiscount int
		wantWriteOff int64
		unlimited    bool
	}{
		{name: "no rank claim is the default tier", rank: nil, wantDiscount: 500, wantWriteOff: 0},
		{name: "an executive", rank: intPtr(50), wantDiscount: 500, wantWriteOff: 0},
		{name: "a team lead", rank: intPtr(30), wantDiscount: 800, wantWriteOff: 0},
		{name: "a manager", rank: intPtr(20), wantDiscount: 1200, wantWriteOff: 50000},
		{name: "a senior manager", rank: intPtr(15), wantDiscount: 1500, wantWriteOff: 200000},
		{name: "the administrator tier", rank: intPtr(10), wantDiscount: 10000, unlimited: true},
		{name: "the owner", rank: intPtr(0), wantDiscount: 10000, unlimited: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.wantDiscount, p.DiscountLimitBps(tc.rank))
			got := p.WriteOffLimit(tc.rank)
			require.Equal(t, tc.unlimited, got.Unlimited)
			if !tc.unlimited {
				require.Equal(t, tc.wantWriteOff, got.Paise)
			}
		})
	}
}

func TestApprovals_TheCompanyCapBoundsEveryTier(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default()
	p.Pricing.DiscountMaxBps = 1000
	require.Equal(t, 1000, p.DiscountLimitBps(intPtr(15)), "a tier above the cap reads as the cap")
	require.Equal(t, 1000, p.DiscountLimitBps(intPtr(0)))
	require.Equal(t, 800, p.DiscountLimitBps(intPtr(30)))
}

func TestApprovals_TiersMustNotFallBelowTheTierUnder(t *testing.T) {
	t.Parallel()
	_, errs := commercepolicy.Apply(commercepolicy.Default(), commercepolicy.Changes{
		"approvals.discount_limit_bps.manager": json.RawMessage(`700`),
	}, approvalsNow)
	require.Equal(t, []string{commercepolicy.CodeTierOrder}, errs["approvals.discount_limit_bps.manager"])

	_, errs = commercepolicy.Apply(commercepolicy.Default(), commercepolicy.Changes{
		"approvals.write_off_limit_paise.default": json.RawMessage(`100`),
	}, approvalsNow)
	require.Equal(t, []string{commercepolicy.CodeTierOrder}, errs["approvals.write_off_limit_paise.team_lead"])

	res, errs := commercepolicy.Apply(commercepolicy.Default(), commercepolicy.Changes{
		"approvals.discount_limit_bps.default": json.RawMessage(`300`),
	}, approvalsNow)
	require.Empty(t, errs)
	require.Equal(t, []string{"approvals.discount_limit_bps.default"}, res.Changed)
}

func TestApprovals_KeysAreInTheRegistry(t *testing.T) {
	t.Parallel()
	want := map[string]bool{}
	for _, tier := range []string{"default", "team_lead", "manager", "senior_manager"} {
		want["approvals.discount_limit_bps."+tier] = true
		want["approvals.write_off_limit_paise."+tier] = true
	}
	for _, info := range commercepolicy.Describe() {
		if want[info.Key] {
			require.Equal(t, "approvals", info.Group)
			require.Equal(t, commercepolicy.KindInt, info.Kind)
			delete(want, info.Key)
		}
	}
	require.Empty(t, want)
}
