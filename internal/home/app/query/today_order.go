package query

import (
	"cmp"
	"slices"
)

// The flags a "today" row may carry (the web colours a row by it). Every place a row is flagged uses
// these names, and each has its urgency tier in todayFlagTier (GOR-M2: a typo or a renamed flag can no
// longer drop a row into the bottom tier unnoticed; TestTodayTier_EveryFlagHasItsTier).
const (
	flagOverdue  = "overdue"  // a debt or a deadline already past
	flagLate     = "late"     // a date passed, not yet overdue
	flagOver24h  = "over_24h" // an order waiting for its invoice for more than a day
	flagExpiring = "expiring" // a batch inside its expiry warning
	flagExpired  = "expired"  // a batch past its printed expiry, still on hand
	flagHeld     = "held"     // a batch held back from sale
	flagLow      = "low"      // a product below its reorder level (the stock card only)
)

// The urgency tiers of the "today" list, most urgent first. A row's tier follows its flag and its money:
//
//	todayTierOverdue  the flag is "overdue" or "expired" (red: a debt, a deadline or a batch already past)
//	todayTierAtRisk   the flag is "late", "over_24h" or "expiring" (amber: it will be overdue soon)
//	todayTierMoney    no urgent flag but an amount (cheques to deposit, bounced cheques)
//	todayTierRest     everything else (counts to work through: requests, targets, held batches, follow-ups)
const (
	todayTierOverdue = iota
	todayTierAtRisk
	todayTierMoney
	todayTierRest
)

// todayFlagTier is the tier of each flag; "held" is a count to work through, not a deadline.
var todayFlagTier = map[string]int{ //nolint:gochecknoglobals // a read-only table of the flags above
	flagOverdue:  todayTierOverdue,
	flagExpired:  todayTierOverdue,
	flagLate:     todayTierAtRisk,
	flagOver24h:  todayTierAtRisk,
	flagExpiring: todayTierAtRisk,
	flagHeld:     todayTierRest,
	flagLow:      todayTierRest,
}

// todayTier is the urgency tier of one row.
func todayTier(r Row) int {
	// A colleague waiting on a decision goes after the overdue money and before the stock rows.
	if slices.Contains(peopleToday, r.Kind) {
		return todayTierAtRisk
	}
	if r.Flag != nil {
		if tier, ok := todayFlagTier[*r.Flag]; ok && tier != todayTierRest {
			return tier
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
