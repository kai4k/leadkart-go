package company

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
)

// BusinessDayOffsetMinutes is the company's civil-time offset from UTC the business day is read at: the market
// offset of the company policy (commercepolicy's defaults, the one source of that number; IST for an Indian
// company).
func BusinessDayOffsetMinutes() int {
	return commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes
}

// BusinessDay is the company's business day at the instant t: its date at [BusinessDayOffsetMinutes], as a
// date-only value. It is Purchase's one business-day rule: the day a write defaults to, the day the bills are aged
// and the due scan judges at, and a debit note's date, so the date a supplier's credits show for a note is the
// date the apply command holds an application against (applied_before_document).
func BusinessDay(t time.Time) time.Time {
	return expiry.BusinessDay(t, BusinessDayOffsetMinutes())
}
