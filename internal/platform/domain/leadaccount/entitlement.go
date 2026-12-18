package leadaccount

import (
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
)

// istOffsetMinutes is the business day's zone, IST (design call 25): the daily cap counts IST days and the
// allowance's end date is an IST date.
const istOffsetMinutes = 330

// PricingMode says how a company's purchases are charged.
type PricingMode string

const (
	// ModePaid charges the wallet. The paid path is built but gated off until the payment gateway exists:
	// a charge in this mode is refused with [ErrPaidModeUnavailable].
	ModePaid PricingMode = "paid"
	// ModeComplimentary charges nothing: each purchase takes one unit of the allowance staff set.
	ModeComplimentary PricingMode = "complimentary"
)

// Entitlement is what staff granted a company: its pricing mode and, for a complimentary company, the free
// allowance, its end date and its daily cap. Every limit is optional: no allowance is unlimited.
type Entitlement struct {
	Mode           PricingMode
	AllowanceTotal *int
	EndsOn         *time.Time // a date, inclusive
	DailyCap       *int
}

// NewEntitlement validates an entitlement. A complimentary one may carry an allowance (>= 1), an end date (not
// before today) and a daily cap (>= 1); a paid one carries none of the three. today is the IST business day.
func NewEntitlement(mode PricingMode, allowance *int, endsOn *time.Time, dailyCap *int, today time.Time) (Entitlement, error) {
	switch mode {
	case ModePaid:
		if allowance != nil || endsOn != nil || dailyCap != nil {
			return Entitlement{}, fieldcheck.Invalid(ErrInvalid, paidLimitField(allowance, endsOn), "not_allowed", "a paid account carries no allowance, end date or daily cap")
		}
		return Entitlement{Mode: ModePaid}, nil
	case ModeComplimentary:
	default:
		return Entitlement{}, fieldcheck.Invalid(ErrInvalid, "mode", "invalid", "mode %q is neither paid nor complimentary", mode)
	}
	if allowance != nil && (*allowance < 1 || *allowance > MaxCount) {
		return Entitlement{}, fieldcheck.Invalid(ErrInvalid, "allowance_total", "out_of_range", "allowance_total must be 1 to %d", MaxCount)
	}
	if dailyCap != nil && (*dailyCap < 1 || *dailyCap > MaxCount) {
		return Entitlement{}, fieldcheck.Invalid(ErrInvalid, "daily_cap", "out_of_range", "daily_cap must be 1 to %d", MaxCount)
	}
	e := Entitlement{Mode: ModeComplimentary, AllowanceTotal: cloneInt(allowance), DailyCap: cloneInt(dailyCap)}
	if endsOn != nil {
		d := dateOf(*endsOn)
		if d.Before(dateOf(today)) {
			return Entitlement{}, fieldcheck.Invalid(ErrInvalid, "ends_on", "in_the_past", "ends_on is before today")
		}
		e.EndsOn = &d
	}
	return e, nil
}

// MaxCount bounds an allowance and a daily cap (the account's integer columns).
const MaxCount = 1_000_000

// Refusals of a charge (and the codes the views name them by).
var (
	// ErrInvalid is an invariant violation of the aggregate or its inputs.
	ErrInvalid = errors.New("leadaccount: invalid")
	// ErrPaidModeUnavailable: the account is paid and no gateway funds the wallet yet.
	ErrPaidModeUnavailable = errors.New("leadaccount: paid mode is unavailable")
	// ErrAllowanceExhausted: the allowance is used up.
	ErrAllowanceExhausted = errors.New("leadaccount: allowance exhausted")
	// ErrDailyCapReached: today's purchases reached the daily cap.
	ErrDailyCapReached = errors.New("leadaccount: daily cap reached")
	// ErrEntitlementEnded: the allowance's end date has passed.
	ErrEntitlementEnded = errors.New("leadaccount: entitlement ended")
)

// Codes of the refusals, as the wire and the failed purchase name them.
const (
	CodePaidModeUnavailable = "paid_mode_unavailable"
	CodeAllowanceExhausted  = "allowance_exhausted"
	CodeDailyCapReached     = "daily_cap_reached"
	CodeEntitlementEnded    = "entitlement_ended"
)

// CodeOf is the wire code of a refusal of a charge, "" for any other error.
func CodeOf(err error) string {
	switch {
	case errors.Is(err, ErrPaidModeUnavailable):
		return CodePaidModeUnavailable
	case errors.Is(err, ErrAllowanceExhausted):
		return CodeAllowanceExhausted
	case errors.Is(err, ErrDailyCapReached):
		return CodeDailyCapReached
	case errors.Is(err, ErrEntitlementEnded):
		return CodeEntitlementEnded
	}
	return ""
}

// Refusal is why a purchase may not be charged on this entitlement today, or nil. It is the one rule the charge
// and the early refusals of the views both ask (an ended entitlement before an exhausted allowance before a reached
// daily cap). allowanceUsed counts every purchase ever charged; usedToday only those of today (IST business day
// today, a date).
func (e Entitlement) Refusal(allowanceUsed, usedToday int, today time.Time) error {
	if e.Mode != ModeComplimentary {
		return ErrPaidModeUnavailable
	}
	if e.EndsOn != nil && dateOf(today).After(dateOf(*e.EndsOn)) {
		return ErrEntitlementEnded
	}
	if e.AllowanceTotal != nil && allowanceUsed >= *e.AllowanceTotal {
		return ErrAllowanceExhausted
	}
	if e.DailyCap != nil && usedToday >= *e.DailyCap {
		return ErrDailyCapReached
	}
	return nil
}

// BusinessDay is the IST business day (a date at 00:00 UTC) of an instant.
func BusinessDay(now time.Time) time.Time { return expiry.BusinessDay(now, istOffsetMinutes) }

func dateOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func cloneInt(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// paidLimitField names the first limit a paid account was given, the field the refusal is about.
func paidLimitField(allowance *int, endsOn *time.Time) string {
	switch {
	case allowance != nil:
		return "allowance_total"
	case endsOn != nil:
		return "ends_on"
	}
	return "daily_cap"
}

// BusinessDayStart is the instant the IST business day `day` (a date-only value) begins: a day's instants are
// [BusinessDayStart(day), BusinessDayStart(day+1)). The one conversion a "from" and "to" date of a list makes.
func BusinessDayStart(day time.Time) time.Time { return expiry.DayStart(day, istOffsetMinutes) }
