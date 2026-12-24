package platformlead

import "github.com/leadkart/leadkart-go/internal/common/fieldcheck"

// Dynamic pricing for a marketplace purchase (ADR 0065). Price = the tier's
// base price minus discounts driven by (a) the buyer tenant's package and
// (b) how many times the lead is already shared (volume) — the platform earns
// from reselling, so each additional buyer is a little cheaper.
//
// The volume rule is staff's to set (platform.lead_discount_rule); the package
// discount is a hook for the subscription concept that lands later. Everything
// is integer paise — no float money.

// totalDiscountBpsCap caps volume + package discount combined at 50% so a
// purchase always records a positive amount.
const (
	totalDiscountBpsCap = 5000
	bpsDenominator      = 10000
)

// VolumeDiscount is the discount granted per buyer already on a lead, in basis
// points (1 bp = 0.01%), and the most the volume discount alone reaches.
type VolumeDiscount struct {
	PerShareBps int
	CapBps      int
}

// DefaultVolumeDiscount is the rule seeded by migration: 5% per prior buyer, at most 30%.
var DefaultVolumeDiscount = VolumeDiscount{PerShareBps: 500, CapBps: 3000}

// NewVolumeDiscount validates what staff typed: both within 0..50%.
func NewVolumeDiscount(perShareBps, capBps int) (VolumeDiscount, error) {
	for _, f := range []struct {
		field string
		bps   int
	}{{"per_share_bps", perShareBps}, {"cap_bps", capBps}} {
		if f.bps < 0 || f.bps > totalDiscountBpsCap {
			return VolumeDiscount{}, fieldcheck.Invalid(ErrInvalid, f.field, "out_of_range", "%s must be 0 to %d", f.field, totalDiscountBpsCap)
		}
	}
	return VolumeDiscount{PerShareBps: perShareBps, CapBps: capBps}, nil
}

// ComputePurchasePricePaisa returns the price a buyer pays, given the tier
// base price, how many buyers already hold the lead (priorShareCount), the
// volume rule, and the buyer's package discount in basis points (0 until the
// subscription concept exists). A zero base is zero: a complimentary lead
// (amount 0) is allowed.
func ComputePurchasePricePaisa(tierBasePaisa int64, priorShareCount int, rule VolumeDiscount, packageDiscountBps int) int64 {
	if tierBasePaisa <= 0 {
		return 0
	}
	volumeBps := min(priorShareCount*rule.PerShareBps, rule.CapBps)
	totalBps := min(volumeBps+max(packageDiscountBps, 0), totalDiscountBpsCap)
	return tierBasePaisa * int64(bpsDenominator-totalBps) / int64(bpsDenominator)
}
