package commercepolicy

// bpsWhole is 100% in basis points.
const bpsWhole = 10000

// AdvanceRequiredPaise is the advance an order of grandTotalPaise owes before
// it is confirmed: nothing under mode none, any payment at all (one paise)
// under any_amount, a share of the total rounded up under percent, and a set sum
// capped at the total under fixed. A total of zero owes nothing in every mode.
func AdvanceRequiredPaise(p Payment, grandTotalPaise int64) int64 {
	if grandTotalPaise <= 0 {
		return 0
	}
	switch p.AdvanceMode {
	case AdvanceAnyAmount:
		return 1
	case AdvancePercent:
		// Whole and remainder apart, so a large total cannot overflow; the value is at most 100%.
		share := min(max(p.AdvanceValue, 0), bpsWhole)
		return grandTotalPaise/bpsWhole*share + (grandTotalPaise%bpsWhole*share+bpsWhole-1)/bpsWhole
	case AdvanceFixed:
		return max(min(p.AdvanceValue, grandTotalPaise), 0)
	default:
		return 0
	}
}
