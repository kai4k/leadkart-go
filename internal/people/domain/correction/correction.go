// Package correction is a member's request to set the times of one of their days, decided by a manager.
package correction

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

const (
	maxReason = 500
	// WindowDays is how far back a day may still be corrected.
	WindowDays = 31
	// lateNight is how far past its midnight a day's end may lie.
	lateNight = 30 * time.Hour
)

// ErrNotFound says no such correction, or none the caller may see.
var ErrNotFound = errors.New("correction: not found")

// Refusals of a correction.
var (
	ErrPending       = errors.New("correction: one already pending for this day")
	ErrNotPending    = errors.New("correction: not pending")
	ErrOutsideWindow = errors.New("correction: date outside the correction window")
	ErrNoTimes       = errors.New("correction: a start or an end time required")
	ErrStartTime     = errors.New("correction: start time not on the day or in the future")
	ErrEndTime       = errors.New("correction: end time not on the day or in the future")
	ErrReason        = errors.New("correction: a reason of 1 to 500 characters required")
	ErrSelfDecision  = errors.New("correction: nobody decides their own correction")
)

// State is where a correction stands.
type State string

// The states.
const (
	Pending   State = "pending"
	Approved  State = "approved"
	Rejected  State = "rejected"
	Cancelled State = "cancelled"
)

// ID identifies a correction.
type ID string

// AnyState is no state filter.
const AnyState State = ""

// Snapshot is a correction's stored state; a zero StartAt or EndAt keeps the day's own time.
type Snapshot struct {
	ID               ID
	TenantID         tenancy.ID
	Member           string
	BusinessDate     time.Time
	StartAt, EndAt   time.Time
	Reason           string
	State            State
	RequestedBy      string
	RequestedAt      time.Time
	ManagerAtRequest string // empty when the member reports to nobody
	DecidedBy        string
	DecidedAt        time.Time
	DecisionReason   string
}

// Draft is what a new correction says.
type Draft struct {
	ID             ID
	TenantID       tenancy.ID
	Member         string
	BusinessDate   time.Time
	StartAt, EndAt time.Time
	Reason         string
}

// Requested is the event of a correction waiting for a decision.
type Requested struct {
	TenantID         tenancy.ID
	ID               ID
	Member           string
	BusinessDate     time.Time
	ManagerAtRequest string
	At               time.Time
}

// Decided is the event of an approval or a rejection.
type Decided struct {
	TenantID     tenancy.ID
	ID           ID
	Member       string
	BusinessDate time.Time
	State        State
	DecidedBy    string
	At           time.Time
}

// Correction is the aggregate.
type Correction struct {
	s      Snapshot
	events []any
}

func build(d Draft, now time.Time, offsetMinutes int) (Snapshot, error) {
	if d.ID == "" || d.TenantID == "" || d.Member == "" || d.BusinessDate.IsZero() || now.IsZero() {
		return Snapshot{}, errors.New("correction: id, tenant, member, date and time required")
	}
	today := expiry.BusinessDay(now, offsetMinutes)
	if d.BusinessDate.After(today) || d.BusinessDate.Before(today.AddDate(0, 0, -WindowDays)) {
		return Snapshot{}, ErrOutsideWindow
	}
	if d.StartAt.IsZero() && d.EndAt.IsZero() {
		return Snapshot{}, ErrNoTimes
	}
	midnight := expiry.DayStart(d.BusinessDate, offsetMinutes)
	if at := d.StartAt; !at.IsZero() && (at.Before(midnight) || !at.Before(midnight.Add(24*time.Hour)) || at.After(now)) {
		return Snapshot{}, ErrStartTime
	}
	if at := d.EndAt; !at.IsZero() && (at.Before(midnight) || at.After(midnight.Add(lateNight)) || at.After(now)) {
		return Snapshot{}, ErrEndTime
	}
	reason := strings.TrimSpace(d.Reason)
	if reason == "" || utf8.RuneCountInString(reason) > maxReason {
		return Snapshot{}, ErrReason
	}
	return Snapshot{
		ID: d.ID, TenantID: d.TenantID, Member: d.Member, BusinessDate: d.BusinessDate,
		StartAt: d.StartAt.UTC(), EndAt: d.EndAt.UTC(), Reason: reason, RequestedAt: now.UTC(),
	}, nil
}

// NewRequest is a member asking for their own day to be corrected.
func NewRequest(d Draft, manager string, now time.Time, offsetMinutes int) (*Correction, error) {
	s, err := build(d, now, offsetMinutes)
	if err != nil {
		return nil, err
	}
	s.State, s.RequestedBy, s.ManagerAtRequest = Pending, s.Member, manager
	return &Correction{s: s, events: []any{Requested{
		TenantID: s.TenantID, ID: s.ID, Member: s.Member, BusinessDate: s.BusinessDate, ManagerAtRequest: manager, At: s.RequestedAt,
	}}}, nil
}

// NewMark is a manager correcting someone else's day, approved as it is made.
func NewMark(d Draft, by string, now time.Time, offsetMinutes int) (*Correction, error) {
	s, err := build(d, now, offsetMinutes)
	if err != nil {
		return nil, err
	}
	s.State, s.RequestedBy = Pending, by
	c := &Correction{s: s}
	return c, c.Approve(by, now)
}

// UnmarshalFromDB rehydrates a stored correction.
func UnmarshalFromDB(s Snapshot) *Correction { return &Correction{s: s} }

// Snapshot is the correction's state.
func (c *Correction) Snapshot() Snapshot { return c.s }

// Approve accepts the times; the caller applies them to the day in the same transaction.
func (c *Correction) Approve(by string, at time.Time) error {
	return c.decide(Approved, by, "", at)
}

// Reject refuses the times with a reason.
func (c *Correction) Reject(by, reason string, at time.Time) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > maxReason {
		return ErrReason
	}
	return c.decide(Rejected, by, reason, at)
}

func (c *Correction) decide(to State, by, reason string, at time.Time) error {
	switch {
	case by == c.s.Member:
		return ErrSelfDecision
	case c.s.State != Pending:
		return ErrNotPending
	}
	c.s.State, c.s.DecidedBy, c.s.DecidedAt, c.s.DecisionReason = to, by, at.UTC(), reason
	c.recordEvent(Decided{
		TenantID: c.s.TenantID, ID: c.s.ID, Member: c.s.Member, BusinessDate: c.s.BusinessDate,
		State: to, DecidedBy: by, At: c.s.DecidedAt,
	})
	return nil
}

func (c *Correction) recordEvent(e any) { c.events = append(c.events, e) }

// Cancel withdraws a pending correction; only its requester may, anyone else reads it as absent.
func (c *Correction) Cancel(by string, at time.Time) error {
	switch {
	case by != c.s.RequestedBy:
		return ErrNotFound
	case c.s.State != Pending:
		return ErrNotPending
	}
	c.s.State, c.s.DecidedBy, c.s.DecidedAt = Cancelled, by, at.UTC()
	return nil
}

// PullEvents drains the recorded events.
func (c *Correction) PullEvents() []any {
	out := c.events
	c.events = nil
	return out
}

// Repository stores corrections.
type Repository interface {
	// Add stores a new correction; a second pending one of a member and date is ErrPending.
	Add(ctx context.Context, c *Correction) error
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Correction, error)
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Correction) (bool, error)) error
}
