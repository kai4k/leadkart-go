package query

import (
	"cmp"
	"slices"
)

// The urgency tiers of the "today" list, most urgent first. A row's tier follows its flag and its money:
//
//	todayTierOverdue  the flag is "overdue" (red: a debt or a deadline already past)
//	todayTierAtRisk   the flag is "late", "over_24h", "expiring" or "expired" (amber: it will be overdue soon)
//	todayTierMoney    no flag but an amount (cheques to deposit, bounced cheques)
//	todayTierRest     everything else (counts to work through: requests, targets, held batches, follow-ups)
const (
	todayTierOverdue = iota
	todayTierAtRisk
	todayTierMoney
	todayTierRest
)

// todayTier is the urgency tier of one row.
func todayTier(r Row) int {
	if r.Flag != nil {
		switch *r.Flag {
		case "overdue":
			return todayTierOverdue
		case "late", flagOver24h, "expiring", "expired":
			return todayTierAtRisk
		}
	}
	if r.AmountPaise != nil {
		return todayTierMoney
	}
	return todayTierRest
}

// sortTodayByUrgency orders the rows most urgent first: by tier, then the larger amount first (a row
// with no amount counts as zero), then the order the Home lists its kinds in (todayByKind), because the
// sort is stable and the rows arrive in that order. The same facts always give the same list.
func sortTodayByUrgency(rows []Row) {
	slices.SortStableFunc(rows, func(a, b Row) int {
		if ta, tb := todayTier(a), todayTier(b); ta != tb {
			return ta - tb
		}
		return cmp.Compare(amountOf(b), amountOf(a))
	})
}

func amountOf(r Row) int64 {
	if r.AmountPaise == nil {
		return 0
	}
	return *r.AmountPaise
}
