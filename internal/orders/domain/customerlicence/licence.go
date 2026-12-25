// Package customerlicence judges a customer's drug licences, replicated from CRM, on a company business day.
package customerlicence

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/drugschedule"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// Licence is one drug licence of a customer. ValidTo is YYYY-MM-DD; empty when not known.
type Licence struct {
	Number  string `json:"number"`
	ValidTo string `json:"valid_to,omitzero"`
	Active  bool   `json:"active"`
}

// Standing is what a quotation warns about.
type Standing string

// The standings.
const (
	StandingNone          Standing = "none"
	StandingMissing       Standing = "missing"
	StandingExpired       Standing = "expired"
	StandingExpiringSoon  Standing = "expiring_soon"
	StandingUnknownExpiry Standing = "unknown_expiry"
)

const soonDays = 30

// ErrMissing refuses an order with a prescription-schedule line.
var ErrMissing = errors.New("orders: the customer has no drug licence on file")

// ErrExpired refuses it too.
var ErrExpired = errors.New("orders: the customer's drug licences have expired")

// Required reports whether goods of the schedule may only be sold to a licensed buyer.
func Required(s drugschedule.Schedule) bool {
	return s == drugschedule.ScheduleH || s == drugschedule.ScheduleH1 || s == drugschedule.ScheduleX
}

// RequiredFor reports whether any line needs a licensed buyer, as quoted or as the product master (current, by
// product id) says now. A product missing from current cannot be judged, so it needs one.
func RequiredFor(items []quotation.LineItem, current map[string]quotation.CatalogPrice) bool {
	return slices.ContainsFunc(items, func(it quotation.LineItem) bool {
		p, ok := current[it.ProductID]
		return !ok || Required(it.Schedule) || Required(p.Schedule)
	})
}

// Judge is the standing of the active licences on day: the best licence decides.
func Judge(ls []Licence, day time.Time) Standing {
	today, soon := day.Format(time.DateOnly), day.AddDate(0, 0, soonDays).Format(time.DateOnly)
	best, unknown, expiring, any := false, false, false, false
	for _, l := range ls {
		if !l.Active {
			continue
		}
		any = true
		switch {
		case l.ValidTo == "":
			unknown = true
		case l.ValidTo > soon:
			best = true
		case l.ValidTo >= today:
			expiring = true
		}
	}
	switch {
	case !any:
		return StandingMissing
	case best:
		return StandingNone
	case expiring:
		return StandingExpiringSoon
	case unknown:
		return StandingUnknownExpiry
	}
	return StandingExpired
}

// Check refuses a prescription-schedule sale to a customer with no active licence, or only expired ones.
// A licence with no known expiry does not block.
func Check(ls []Licence, day time.Time) error {
	switch Judge(ls, day) {
	case StandingMissing:
		return ErrMissing
	case StandingExpired:
		var numbers []string
		for _, l := range ls {
			if l.Active {
				numbers = append(numbers, l.Number)
			}
		}
		slices.Sort(numbers)
		return fmt.Errorf("%w: %s", ErrExpired, strings.Join(numbers, ", "))
	default:
		return nil
	}
}
