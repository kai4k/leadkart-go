package batch

import (
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
)

// SaleWindow is a company's expiry rule resolved for one moment: the business day (the date at the
// company's UTC offset), the stop-before months and the ONE SQL bound every stock query compares
// expiry_date to. It is a value of the domain: a handler reads the company policy through its own
// port and calls [SaleWindowFrom].
type SaleWindow struct {
	// Today is the business day: the date at the company's UTC offset (midnight UTC, a date-only value).
	Today time.Time
	// StopMonthsBefore is the company's expiry.stop_months_before.
	StopMonthsBefore int
	// OffsetMinutes is the company's expiry.business_day_utc_offset_minutes.
	OffsetMinutes int
	// WarningDays is the company's expiry warning tiers (descending).
	WarningDays []int
	// Policy is the company policy the window was resolved from (the company lists the stock and
	// product read models label ids from).
	Policy commercepolicy.Policy
	// MinSellable is the one SQL bound: a batch is sellable exactly when expiry_date >= MinSellable.
	MinSellable time.Time
}

// SaleWindowFrom resolves the window for an instant under a policy.
func SaleWindowFrom(p commercepolicy.Policy, now time.Time) SaleWindow {
	// policy-reads: expiry.stop_months_before expiry.warning_days
	off := p.Expiry.BusinessDayUTCOffsetMinutes
	n := p.Expiry.StopMonthsBefore
	today := expiry.BusinessDay(now, off)
	return SaleWindow{
		Today: today, StopMonthsBefore: n, OffsetMinutes: off,
		WarningDays: append([]int{}, p.Expiry.WarningDays...), Policy: p.Clone(),
		MinSellable: expiry.MinSellableExpiry(today, n),
	}
}

// IsSellable reports whether a batch with this stored expiry may be sold today.
func (w SaleWindow) IsSellable(expiryDate time.Time) bool {
	return expiry.IsSellable(expiryDate, w.Today, w.StopMonthsBefore)
}

// IsPastPrintedExpiry reports whether the printed expiry month is over today.
func (w SaleWindow) IsPastPrintedExpiry(expiryDate time.Time) bool {
	return expiry.IsPastPrintedExpiry(expiryDate, w.Today)
}

// LastSellableDay is the last day a batch with this expiry may be sold.
func (w SaleWindow) LastSellableDay(expiryDate time.Time) time.Time {
	return expiry.LastSellableDay(expiryDate, w.StopMonthsBefore)
}

// DaysLeft is the days from today to the last sellable day (negative once past).
func (w SaleWindow) DaysLeft(expiryDate time.Time) int {
	return expiry.DaysLeft(expiryDate, w.Today, w.StopMonthsBefore)
}

// ManufactureDateInFuture reports whether a manufacture date is after the company business day (a
// timestamp later today, UTC, is not tomorrow, whatever its time of day). No date is never in the future.
func (w SaleWindow) ManufactureDateInFuture(mfg time.Time) bool {
	return !mfg.IsZero() && expiry.BusinessDay(mfg, w.OffsetMinutes).After(w.Today)
}

// CheckInbound refuses stock coming into a batch whose printed expiry month is over: [ErrExpired].
func (w SaleWindow) CheckInbound(expiryDate time.Time) error {
	if w.IsPastPrintedExpiry(expiryDate) {
		return fmt.Errorf("%w: printed expiry %s", ErrExpired, expiry.PrintedMonth(expiryDate))
	}
	return nil
}

// CheckManufactureDate refuses a manufacture date after the company business day:
// [ErrManufactureDateInFuture]. A batch cannot have been made tomorrow.
func (w SaleWindow) CheckManufactureDate(mfg time.Time) error {
	if w.ManufactureDateInFuture(mfg) {
		return fmt.Errorf("%w: manufacture_date %s", ErrManufactureDateInFuture, mfg.Format(time.DateOnly))
	}
	return nil
}
