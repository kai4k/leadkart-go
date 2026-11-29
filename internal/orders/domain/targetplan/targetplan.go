// Package targetplan is the sales-target aggregate: one plan per member per month, a money
// value (optional) plus up to MaxLines product lines in boxes. A team's target is never
// stored: it is the sum of the plans of its subtree, computed by the reads. A plan is never
// deleted; clearing sets its value to nil and the history keeps every earlier version.
package targetplan

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaxLines is how many product lines a plan carries.
const MaxLines = 200

// MaxReasonChars is the history reason column limit, in characters.
const MaxReasonChars = 500

// ErrInvalidPeriod is a month that is not YYYY-MM.
var ErrInvalidPeriod = errors.New("targetplan: invalid period")

// ErrNotFound is a plan that is not stored.
var ErrNotFound = errors.New("targetplan: not found")

// ErrInvalidPlan is a plan that breaks a rule of its own (a negative value, a bad line).
var ErrInvalidPlan = errors.New("targetplan: invalid plan")

// ErrVersionConflict is a plan changed since the caller read it.
var ErrVersionConflict = errors.New("targetplan: version conflict")

// StaleError is a save the store refused because the member-month changed under it: a first
// plan that a concurrent save stored first. It matches [ErrVersionConflict].
type StaleError struct {
	MembershipID   membership.ID
	Period         Period
	CurrentVersion int
}

func (e *StaleError) Error() string {
	return fmt.Sprintf("targetplan: plan of %s for %s is at version %d", e.MembershipID, e.Period, e.CurrentVersion)
}

// Is makes errors.Is(err, ErrVersionConflict) true.
func (e *StaleError) Is(target error) bool { return target == ErrVersionConflict }

// periodLayout is the wire form of a month.
const periodLayout = "2006-01"

var periodRE = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])$`)

// Period is a calendar month of the company, "YYYY-MM". Months order as text.
type Period string

// ParsePeriod validates a period.
func ParsePeriod(s string) (Period, error) {
	if !periodRE.MatchString(s) {
		return "", fmt.Errorf("%w: %q", ErrInvalidPeriod, s)
	}
	return Period(s), nil
}

// String is the wire form.
func (p Period) String() string { return string(p) }

// Start is the first day of the month as a UTC calendar date (midnight UTC).
func (p Period) Start() time.Time {
	if !periodRE.MatchString(string(p)) {
		return time.Time{}
	}
	year, _ := strconv.Atoi(string(p[:4]))
	month, _ := strconv.Atoi(string(p[5:]))
	return time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
}

// Next is the following month.
func (p Period) Next() Period { return Period(p.Start().AddDate(0, 1, 0).Format(periodLayout)) }

// Prev is the month before.
func (p Period) Prev() Period { return Period(p.Start().AddDate(0, -1, 0).Format(periodLayout)) }

// PeriodOf is the month a business date falls in.
func PeriodOf(day time.Time) Period { return Period(day.Format(periodLayout)) }

// Line is a product target in boxes.
type Line struct {
	ProductID string
	Quantity  int64
}

// Change is who changed a plan and why: what the history row records. Actor is empty when
// platform staff made the change (ActSub then names the operator's subject).
type Change struct {
	Actor  membership.ID
	ActSub string
	Reason string
}

// Plan is one member's target for one month.
type Plan struct {
	tenantID     tenant.ID
	id           string
	membershipID membership.ID
	period       Period
	valuePaise   *int64
	lines        []Line
	version      int
	updatedBy    membership.ID
	updatedAt    time.Time
	pending      *Change
	events       []SetEvent
}

// New is the empty plan of a member-month that has none yet (version 0, not yet stored).
func New(tenantID tenant.ID, id string, member membership.ID, period Period) (*Plan, error) {
	if tenantID == "" || id == "" || member == "" {
		return nil, fmt.Errorf("%w: tenant, id and member required", ErrInvalidPlan)
	}
	if _, err := ParsePeriod(string(period)); err != nil {
		return nil, err
	}
	return &Plan{tenantID: tenantID, id: id, membershipID: member, period: period}, nil
}

// Snapshot is the persistence DTO for [UnmarshalFromDB].
type Snapshot struct {
	TenantID     tenant.ID
	ID           string
	MembershipID membership.ID
	Period       Period
	ValuePaise   *int64
	Lines        []Line
	Version      int
	UpdatedBy    membership.ID
	UpdatedAt    time.Time
}

// UnmarshalFromDB rehydrates a plan without validating. Adapter only.
func UnmarshalFromDB(s Snapshot) *Plan {
	return &Plan{
		tenantID: s.TenantID, id: s.ID, membershipID: s.MembershipID, period: s.Period,
		valuePaise: copyInt(s.ValuePaise), lines: slices.Clone(s.Lines), version: s.Version,
		updatedBy: s.UpdatedBy, updatedAt: s.UpdatedAt,
	}
}

func copyInt(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// SetInput is a change to a plan.
type SetInput struct {
	// ValuePaise nil clears the value.
	ValuePaise      *int64
	Lines           []Line
	ExpectedVersion int
	// Change.Reason is trimmed; a reason of spaces is no reason.
	Change Change
	// MemberActive is whether the member still works for the company (the event carries it:
	// a leaver is not told of a change to a month they no longer work).
	MemberActive bool
	Now          time.Time
}

// Set replaces the plan's value and lines. It reports whether anything changed: an identical
// plan keeps its version and records nothing. A stale ExpectedVersion is [ErrVersionConflict].
func (p *Plan) Set(in SetInput) (bool, error) {
	if in.ExpectedVersion != p.version {
		return false, fmt.Errorf("%w: have %d, expected %d", ErrVersionConflict, p.version, in.ExpectedVersion)
	}
	if in.ValuePaise != nil && *in.ValuePaise < 0 {
		return false, fmt.Errorf("%w: value must not be negative", ErrInvalidPlan)
	}
	if len(in.Lines) > MaxLines {
		return false, fmt.Errorf("%w: at most %d product lines", ErrInvalidPlan, MaxLines)
	}
	in.Change.Reason = strings.TrimSpace(in.Change.Reason)
	if err := textlimit.Chars("reason", in.Change.Reason, MaxReasonChars); err != nil {
		return false, err
	}
	seen := make(map[string]struct{}, len(in.Lines))
	for _, l := range in.Lines {
		if l.ProductID == "" || l.Quantity <= 0 {
			return false, fmt.Errorf("%w: a line needs a product and a positive quantity", ErrInvalidPlan)
		}
		if _, dup := seen[l.ProductID]; dup {
			return false, fmt.Errorf("%w: a product appears once", ErrInvalidPlan)
		}
		seen[l.ProductID] = struct{}{}
	}
	lines := sortedLines(in.Lines)
	if equalValue(p.valuePaise, in.ValuePaise) && slices.Equal(sortedLines(p.lines), lines) {
		// also a member-month that never had a plan and is "set" to nothing
		return false, nil
	}
	previous := copyInt(p.valuePaise)
	p.valuePaise = copyInt(in.ValuePaise)
	p.lines = lines
	p.version++
	p.updatedBy = in.Change.Actor
	p.updatedAt = in.Now
	c := in.Change
	p.pending = &c
	p.events = append(p.events, SetEvent{
		TenantID: p.tenantID, PlanID: p.id, MembershipID: p.membershipID, Period: p.period,
		ValuePaise: copyInt(p.valuePaise), PreviousValuePaise: previous, MemberActive: in.MemberActive,
		Version: p.version, ChangedBy: in.Change.Actor, At: in.Now,
	})
	return true, nil
}

// SetEvent is a plan's value or lines changing: the member whose month it is hears of it when
// the money target changed to a value and they still work for the company.
type SetEvent struct {
	TenantID     tenant.ID
	PlanID       string
	MembershipID membership.ID
	Period       Period
	ValuePaise   *int64
	// PreviousValuePaise is the value before the change (nil when there was none): equal to
	// ValuePaise on a change of the product lines alone.
	PreviousValuePaise *int64
	// MemberActive is whether the member is active (a leaver's plan can still be corrected).
	MemberActive bool
	Version      int
	// ChangedBy is empty when platform staff made the change.
	ChangedBy membership.ID
	At        time.Time
}

// ValueChanged reports whether the change set the money target to a new value (a clearing,
// or a change of the product lines alone, is not one).
func (e SetEvent) ValueChanged() bool {
	return e.ValuePaise != nil && !equalValue(e.ValuePaise, e.PreviousValuePaise)
}

// PullEvents returns the events recorded since the last pull, once.
func (p *Plan) PullEvents() []SetEvent {
	out := p.events
	p.events = nil
	return out
}

// sortedLines is a copy of l ordered by product: the one order a plan's lines are kept and
// compared in.
func sortedLines(l []Line) []Line {
	out := slices.Clone(l)
	slices.SortFunc(out, func(a, b Line) int { return strings.Compare(a.ProductID, b.ProductID) })
	return out
}

func equalValue(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// TenantID is the company.
func (p *Plan) TenantID() tenant.ID { return p.tenantID }

// ID is the plan's identity.
func (p *Plan) ID() string { return p.id }

// MembershipID is the member the plan is for.
func (p *Plan) MembershipID() membership.ID { return p.membershipID }

// Period is the month.
func (p *Plan) Period() Period { return p.period }

// ValuePaise is the money target, nil when none (never set or cleared).
func (p *Plan) ValuePaise() *int64 { return copyInt(p.valuePaise) }

// Lines are the product targets, ordered by product.
func (p *Plan) Lines() []Line { return slices.Clone(p.lines) }

// Version counts the changes; 0 is a member-month with no stored plan.
func (p *Plan) Version() int { return p.version }

// UpdatedBy is the member who last changed it (empty when platform staff did).
func (p *Plan) UpdatedBy() membership.ID { return p.updatedBy }

// UpdatedAt is when it last changed.
func (p *Plan) UpdatedAt() time.Time { return p.updatedAt }

// TakeChange returns the change not yet persisted, once, and nil after.
func (p *Plan) TakeChange() *Change {
	c := p.pending
	p.pending = nil
	return c
}

// Member is one person of the targets tree: Identity's data, bound at the composition root.
type Member struct {
	MembershipID string
	PersonID     string
	Name         string
	Active       bool
	// ReportsTo is the manager's membership id, "" for a root.
	ReportsTo string
	// Rank is the member's seniority (ADR 0069: the lowest level among their live roles, lower
	// is more senior; 99 with none): who may set their target follows it.
	Rank int
}

// MemberLister names the members of a company.
type MemberLister interface {
	// Members returns the given members (any status), or every member of the company when
	// all. A member that is not in the company is absent from the answer.
	Members(ctx context.Context, tenantID tenant.ID, ids []string, all bool) ([]Member, error)
	// Sellers answers which of the members can own customers, the people a sales target is
	// for (the order's credit goes to the customer lead's assignee): those whose roles hold
	// the lead-working permission (crm.leads.manage), and anyone a lead is assigned to now.
	// One bounded read per call, whatever the number of members.
	Sellers(ctx context.Context, tenantID tenant.ID, ids []string) (map[string]bool, error)
}

// Products names catalogue products: Inventory's data, bound at the composition root.
type Products interface {
	// ProductNames answers the name of each product that exists, active or not.
	ProductNames(ctx context.Context, tenantID tenant.ID, ids []string) (map[string]string, error)
	// ActiveProducts answers which of the products are active (and not removed): the ones a
	// target line may name.
	ActiveProducts(ctx context.Context, tenantID tenant.ID, ids []string) (map[string]bool, error)
}

// Repository stores plans.
type Repository interface {
	// UpdateByID locks one stored plan and lets fn change it; fn returns true to persist the
	// change (and its history row). A plan that does not exist is [ErrNotFound].
	UpdateByID(ctx context.Context, tenantID tenant.ID, id string, fn func(*Plan) (bool, error)) error
	// UpdateMonth locks the plans of members for one month, gives fn a map holding a plan
	// for EVERY asked member (a member without a stored plan gets an empty one at version 0),
	// and persists the plans fn changed ([Plan.TakeChange] non-nil) with their history rows,
	// all in one transaction. fn returns false (or an error) to persist nothing.
	UpdateMonth(ctx context.Context, tenantID tenant.ID, period Period, members []membership.ID,
		fn func(plans map[membership.ID]*Plan) (bool, error)) error
}
