package query_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/platform/app/query"
)

func TestMarketplaceLeadQualityScore(t *testing.T) {
	t.Parallel()
	require.Zero(t, query.MarketplaceLead{}.QualityScore())
	require.Equal(t, 100, query.MarketplaceLead{
		GstVerified: true, HasGst: true, HasDrugLicence: true, OrderValueRank: 4,
		BuyTimeline: "WithinWeek", ProductRanges: []string{"General"},
	}.QualityScore())
	require.Equal(t, 20, query.MarketplaceLead{HasGst: true, OrderValueRank: 1, BuyTimeline: "WithinMonth"}.QualityScore())
}
