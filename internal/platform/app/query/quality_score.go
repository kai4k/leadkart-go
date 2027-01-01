package query

import "github.com/leadkart/leadkart-go/internal/platform/domain/leadform"

// QualityScore rates 0 to 100 how much is known and proven about a lead: drug licence 35, GSTIN
// verified 25 (only declared 10), order value up to 20, how soon they buy up to 15, product ranges 5.
func (l MarketplaceLead) QualityScore() int {
	score := 5 * l.OrderValueRank
	if l.HasDrugLicence {
		score += 35
	}
	switch {
	case l.GstVerified:
		score += 25
	case l.HasGst:
		score += 10
	}
	switch leadform.BuyTimeline(l.BuyTimeline) {
	case leadform.BuyTimelineWithinWeek:
		score += 15
	case leadform.BuyTimelineWithin15Days:
		score += 10
	case leadform.BuyTimelineWithinMonth:
		score += 5
	}
	if len(l.ProductRanges) > 0 {
		score += 5
	}
	return score
}
