// Package activitytarget is a member's activity targets for one month.
package activitytarget

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The metrics a target is set for. Wire- and storage-stable.
const (
	Calls            = "calls"
	ConnectedCalls   = "connected_calls"
	NewCustomers     = "new_customers"
	CollectionsPaise = "collections_paise"
	Quotations       = "quotations"
	Orders           = "orders"
)

// Metrics are the metrics, in the order a grid shows them.
var Metrics = []string{Calls, ConnectedCalls, NewCustomers, CollectionsPaise, Quotations, Orders}

// ErrInvalid is an unknown metric, a negative value or a malformed month.
var ErrInvalid = errors.New("activity target: invalid")

// StaleError is a plan changed since the caller read it.
type StaleError struct {
	MembershipID   string
	CurrentVersion int
}

func (e *StaleError) Error() string {
	return "activity target: member " + e.MembershipID + " changed"
}

// Plan is one member's targets for one month. Version 0 is not stored.
type Plan struct {
	tenantID     tenancy.ID
	membershipID string
	period       string
	targets      map[string]int64
	version      int
	updatedBy    string
	updatedAt    time.Time
	dirty        bool
}

// PeriodLayout is the "YYYY-MM" form of a month.
const PeriodLayout = "2006-01"

// ParsePeriod checks a "YYYY-MM" month.
func ParsePeriod(raw string) (time.Time, error) {
	t, err := time.Parse(PeriodLayout, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: period %q", ErrInvalid, raw)
	}
	return t.UTC(), nil
}

// New is the empty plan of a member who has none yet.
func New(tenantID tenancy.ID, membershipID, period string) (*Plan, error) {
	if tenantID == "" || membershipID == "" {
		return nil, fmt.Errorf("%w: tenant and member required", ErrInvalid)
	}
	if _, err := ParsePeriod(period); err != nil {
		return nil, err
	}
	return &Plan{tenantID: tenantID, membershipID: membershipID, period: period, targets: map[string]int64{}}, nil
}

// UnmarshalFromDB rehydrates a stored plan.
func UnmarshalFromDB(tenantID tenancy.ID, membershipID, period string, targets map[string]int64, version int, updatedBy string, updatedAt time.Time) *Plan {
	if targets == nil {
		targets = map[string]int64{}
	}
	return &Plan{tenantID: tenantID, membershipID: membershipID, period: period, targets: targets, version: version, updatedBy: updatedBy, updatedAt: updatedAt}
}

// TenantID is the company.
func (p *Plan) TenantID() tenancy.ID { return p.tenantID }

// MembershipID is whose plan it is.
func (p *Plan) MembershipID() string { return p.membershipID }

// Period is the month, "YYYY-MM".
func (p *Plan) Period() string { return p.period }

// Targets is a copy of the values set.
func (p *Plan) Targets() map[string]int64 { return maps.Clone(p.targets) }

// Version counts the saves.
func (p *Plan) Version() int { return p.version }

// UpdatedBy is the member who last saved; empty for platform staff.
func (p *Plan) UpdatedBy() string { return p.updatedBy }

// UpdatedAt is the last save.
func (p *Plan) UpdatedAt() time.Time { return p.updatedAt }

// Dirty reports whether Set changed anything since rehydration.
func (p *Plan) Dirty() bool { return p.dirty }

// Set changes the named metrics: a value sets one, nil clears it, a metric not named stays. Saving
// what is already stored changes nothing, whatever version the caller read.
func (p *Plan) Set(values map[string]*int64, expectedVersion int, actor string, now time.Time) error {
	next := maps.Clone(p.targets)
	for metric, v := range values {
		switch {
		case !slices.Contains(Metrics, metric):
			return fmt.Errorf("%w: unknown metric %q", ErrInvalid, metric)
		case v == nil:
			delete(next, metric)
		case *v < 0:
			return fmt.Errorf("%w: %s must not be negative", ErrInvalid, metric)
		default:
			next[metric] = *v
		}
	}
	if maps.Equal(next, p.targets) {
		return nil
	}
	if expectedVersion != p.version {
		return &StaleError{MembershipID: p.membershipID, CurrentVersion: p.version}
	}
	p.targets, p.version, p.updatedBy, p.updatedAt, p.dirty = next, p.version+1, actor, now, true
	return nil
}

// Repository stores plans.
type Repository interface {
	// UpdateByID saves one month's grid, its id the month: it locks the month's plans of members, gives fn a plan for EVERY asked member
	// (an empty one at version 0 where none is stored) and persists the dirty ones, all in one
	// transaction. An error from fn persists nothing.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, period string, members []memberid.ID,
		fn func(plans map[memberid.ID]*Plan) error) error
}

// Member is one person a target can be given to, as Identity describes them.
type Member struct {
	MembershipID string
	PersonID     string
	Name         string
	Active       bool
	ReportsTo    string
	Rank         int
	// JoinedAt and LeftAt date the membership; LeftAt is zero while the member has not left.
	JoinedAt, LeftAt time.Time
}

// MemberLister answers the company's members: all of them, or the named ones. An id that is not a
// member of the company is left out.
type MemberLister interface {
	Members(ctx context.Context, tenantID tenancy.ID, ids []string, all bool) ([]Member, error)
}
