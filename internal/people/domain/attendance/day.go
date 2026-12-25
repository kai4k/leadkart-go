// Package attendance is one member's working day: started, then ended. It records times only, no location.
package attendance

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

const maxNote = 500

// ErrNotFound means the member has no such day.
var ErrNotFound = errors.New("attendance: day not found")

// Refusals of a day.
var (
	ErrNotStarted     = errors.New("attendance: day not started")
	ErrAlreadyStarted = errors.New("attendance: day already started")
	ErrAlreadyEnded   = errors.New("attendance: day already ended")
	ErrEndBeforeStart = errors.New("attendance: end before start")
	ErrNote           = errors.New("attendance: note too long")
)

// ID identifies a day.
type ID string

// Snapshot is a day's stored state; a zero EndedAt is a day still open.
type Snapshot struct {
	ID            ID
	TenantID      tenancy.ID
	Member        string
	BusinessDate  time.Time
	StartedAt     time.Time
	EndedAt       time.Time
	LateMinutes   int
	WorkedMinutes int
	StartNote     string
	EndNote       string
}

// Started is the event of a day that began.
type Started struct {
	TenantID     tenancy.ID
	ID           ID
	Member       string
	BusinessDate time.Time
	StartedAt    time.Time
	Late         bool
}

// Ended is the event of a day that was closed.
type Ended struct {
	TenantID      tenancy.ID
	ID            ID
	Member        string
	BusinessDate  time.Time
	StartedAt     time.Time
	EndedAt       time.Time
	WorkedMinutes int
}

// Day is the aggregate, one per member and business date.
type Day struct {
	s      Snapshot
	events []any
}

// NewDay begins a day at the given instant. It is late by the minutes past work start plus grace, in the
// civil time offsetMinutes east of UTC.
func NewDay(id ID, tenantID tenancy.ID, member string, businessDate, at time.Time, note string, rules workdaypolicy.Settings, offsetMinutes int) (*Day, error) {
	if id == "" || tenantID == "" || member == "" || businessDate.IsZero() || at.IsZero() {
		return nil, errors.New("attendance: id, tenant, member, date and time required")
	}
	if utf8.RuneCountInString(note) > maxNote {
		return nil, ErrNote
	}
	d := &Day{s: Snapshot{
		ID: id, TenantID: tenantID, Member: member, BusinessDate: businessDate, StartedAt: at.UTC(), StartNote: note,
		LateMinutes: lateMinutes(at, businessDate, rules, offsetMinutes),
	}}
	d.events = append(d.events, Started{
		TenantID: tenantID, ID: id, Member: member, BusinessDate: businessDate, StartedAt: d.s.StartedAt, Late: d.s.LateMinutes > 0,
	})
	return d, nil
}

// UnmarshalFromDB rehydrates a stored day.
func UnmarshalFromDB(s Snapshot) *Day { return &Day{s: s} }

// Snapshot is the day's state.
func (d *Day) Snapshot() Snapshot { return d.s }

// End closes the day; worked minutes are the whole minutes since it started.
func (d *Day) End(at time.Time, note string) error {
	switch {
	case d.s.StartedAt.IsZero():
		return ErrNotStarted
	case !d.s.EndedAt.IsZero():
		return ErrAlreadyEnded
	case at.Before(d.s.StartedAt):
		return ErrEndBeforeStart
	case utf8.RuneCountInString(note) > maxNote:
		return ErrNote
	}
	d.s.EndedAt, d.s.EndNote = at.UTC(), note
	d.s.WorkedMinutes = int(at.Sub(d.s.StartedAt) / time.Minute)
	d.events = append(d.events, Ended{
		TenantID: d.s.TenantID, ID: d.s.ID, Member: d.s.Member, BusinessDate: d.s.BusinessDate,
		StartedAt: d.s.StartedAt, EndedAt: d.s.EndedAt, WorkedMinutes: d.s.WorkedMinutes,
	})
	return nil
}

// PullEvents drains the recorded events.
func (d *Day) PullEvents() []any {
	out := d.events
	d.events = nil
	return out
}

// Repository stores days.
type Repository interface {
	// Add stores a new day; a second day of one member and date is ErrAlreadyStarted.
	Add(ctx context.Context, d *Day) error
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Day, error)
	GetByMemberDate(ctx context.Context, tenantID tenancy.ID, member string, date time.Time) (*Day, error)
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Day) (bool, error)) error
}

// Correct sets the day's times from an approved correction; a zero time keeps the stored one. The day must
// have a start and, when it has an end, end after it.
func (d *Day) Correct(start, end time.Time, rules workdaypolicy.Settings, offsetMinutes int) error {
	if start.IsZero() {
		start = d.s.StartedAt
	}
	if end.IsZero() {
		end = d.s.EndedAt
	}
	switch {
	case start.IsZero():
		return ErrNotStarted
	case !end.IsZero() && !end.After(start):
		return ErrEndBeforeStart
	}
	d.s.StartedAt, d.s.EndedAt, d.s.WorkedMinutes = start.UTC(), time.Time{}, 0
	d.s.LateMinutes = lateMinutes(start, d.s.BusinessDate, rules, offsetMinutes)
	if !end.IsZero() {
		d.s.EndedAt = end.UTC()
		d.s.WorkedMinutes = int(end.Sub(start) / time.Minute)
	}
	return nil
}

func lateMinutes(at, businessDate time.Time, rules workdaypolicy.Settings, offsetMinutes int) int {
	minute := int(at.Sub(expiry.DayStart(businessDate, offsetMinutes)) / time.Minute)
	return max(0, minute-rules.WorkStartMinute-rules.LateGraceMinutes)
}
