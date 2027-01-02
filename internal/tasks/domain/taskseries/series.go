// Package taskseries is the recurring non-lead task: a rule that raises one work item per occurrence.
package taskseries

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// ErrNotFound is a series that does not exist, or one the caller's company cannot see.
var ErrNotFound = errs.New(errs.KindNotFound, "task_series", "task series not found")

var (
	// ErrInvalidType refuses lead work: a series raises manual and custom tasks only.
	ErrInvalidType = errs.New(errs.KindInvalidInput, "task_series", "a series raises manual or custom tasks only")
	// ErrEndBeforeStart is an end date before the start date.
	ErrEndBeforeStart = errs.New(errs.KindInvalidInput, "task_series", "ends_on is before starts_on")
	// ErrInvalid is any other refused value.
	ErrInvalid = errs.New(errs.KindInvalidInput, "task_series", "invalid task series")
)

const (
	titleMax       = 200
	descriptionMax = 2000
	minutesInDay   = 24 * 60
)

// ID identifies a series.
type ID string

// String returns the raw id.
func (id ID) String() string { return string(id) }

// Definition is what a member chooses: everything a create or a change sets.
type Definition struct {
	Title          string
	Description    string
	Type           workitem.Type
	Priority       workitem.Priority
	AssigneeID     string
	ReviewRequired bool
	ReviewerID     string
	Recurrence     Recurrence
	DueMinute      int // minutes after the business day starts
	StartsOn       time.Time
	EndsOn         time.Time // zero: no end
}

func (d Definition) normalize() (Definition, error) {
	d.Title = strings.TrimSpace(d.Title)
	if d.Title == "" || len(d.Title) > titleMax || len(d.Description) > descriptionMax {
		return d, fmt.Errorf("%w: title is 1 to %d characters and description at most %d", ErrInvalid, titleMax, descriptionMax)
	}
	if d.Type != workitem.TypeManual && d.Type != workitem.TypeCustom {
		return d, ErrInvalidType
	}
	if _, err := workitem.ParsePriority(d.Priority.String()); err != nil {
		return d, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if uuid.Validate(d.AssigneeID) != nil {
		return d, fmt.Errorf("%w: assignee required", ErrInvalid)
	}
	switch {
	case !d.ReviewRequired:
		d.ReviewerID = ""
	case uuid.Validate(d.ReviewerID) != nil:
		return d, workitem.ErrReviewerRequired
	case d.ReviewerID == d.AssigneeID:
		return d, workitem.ErrSelfDecision
	}
	if d.DueMinute < 0 || d.DueMinute >= minutesInDay {
		return d, fmt.Errorf("%w: due_minute is 0 to %d", ErrInvalid, minutesInDay-1)
	}
	if d.StartsOn.IsZero() {
		return d, fmt.Errorf("%w: starts_on required", ErrInvalid)
	}
	if !d.EndsOn.IsZero() && d.EndsOn.Before(d.StartsOn) {
		return d, ErrEndBeforeStart
	}
	var err error
	d.Recurrence, err = d.Recurrence.normalize()
	return d, err
}

// Series is the aggregate. It is paused, never deleted.
type Series struct {
	id        ID
	tenantID  tenancy.ID
	def       Definition
	createdBy string
	createdAt time.Time
	version   int64 // bumped by the database on every write
	nextOn    time.Time
	active    bool
	pausedAt  time.Time
	pausedBy  string
	events    []any
}

// NewParams is the input of [New].
type NewParams struct {
	ID          ID
	TenantID    tenancy.ID
	CreatedBy   string
	Definition  Definition
	BusinessDay time.Time // today in the company's civil time
	Now         time.Time
}

// New starts an active series whose first occurrence is today or later.
func New(p NewParams) (*Series, error) {
	if uuid.Validate(p.ID.String()) != nil || p.TenantID.IsZero() || uuid.Validate(p.CreatedBy) != nil || p.Now.IsZero() {
		return nil, fmt.Errorf("%w: id, tenant, creator and time required", ErrInvalid)
	}
	def, err := p.Definition.normalize()
	if err != nil {
		return nil, err
	}
	s := &Series{
		id: p.ID, tenantID: p.TenantID, def: def, createdBy: p.CreatedBy, createdAt: p.Now.UTC(),
		nextOn: def.Recurrence.onOrAfter(latest(def.StartsOn, p.BusinessDay)), active: true,
	}
	s.events = append(s.events, CreatedEvent{SeriesID: s.id, TenantID: s.tenantID, Title: def.Title,
		AssigneeID: def.AssigneeID, CreatedBy: s.createdBy, At: s.createdAt})
	return s, nil
}

// Change replaces the definition. The next date moves only when the dates change, so editing the due time
// never raises a day twice.
func (s *Series) Change(d Definition, businessDay time.Time) error {
	def, err := d.normalize()
	if err != nil {
		return err
	}
	if !def.Recurrence.equal(s.def.Recurrence) || !def.StartsOn.Equal(s.def.StartsOn) {
		s.nextOn = def.Recurrence.onOrAfter(latest(def.StartsOn, businessDay))
	}
	s.def = def
	return nil
}

// Pause stops new occurrences; pausing a paused series does nothing and reports false.
func (s *Series) Pause(by string, now time.Time) bool {
	if !s.active {
		return false
	}
	s.active, s.pausedAt, s.pausedBy = false, now.UTC(), by
	s.events = append(s.events, PausedEvent{SeriesID: s.id, TenantID: s.tenantID, By: by, At: s.pausedAt})
	return true
}

// PauseDeparted pauses a series that still names the people who could not be given an occurrence, so a
// recurring task does not stop unseen. No member paused it.
func (s *Series) PauseDeparted(assignee, reviewer string, now time.Time) bool {
	if s.def.AssigneeID != assignee || s.def.ReviewerID != reviewer {
		return false // edited since the occurrence was raised
	}
	return s.Pause("", now)
}

// Resume starts again from today: the days missed while paused are not raised.
func (s *Series) Resume(by string, now, businessDay time.Time) bool {
	if s.active {
		return false
	}
	s.active, s.pausedAt, s.pausedBy = true, time.Time{}, ""
	s.nextOn = latest(s.nextOn, s.def.Recurrence.onOrAfter(latest(s.def.StartsOn, businessDay)))
	s.events = append(s.events, ResumedEvent{SeriesID: s.id, TenantID: s.tenantID, By: by, At: now.UTC()})
	return true
}

// Occur raises the next occurrence when its business day has started, and moves on to the following one.
// One call raises one day, so a scan that was down catches up one day per pass.
func (s *Series) Occur(businessDay time.Time, offsetMinutes int, now time.Time) bool {
	date := s.nextOn
	if !s.active || date.After(businessDay) || (!s.def.EndsOn.IsZero() && date.After(s.def.EndsOn)) {
		return false
	}
	s.nextOn = s.def.Recurrence.Next(date)
	s.events = append(s.events, OccurredEvent{
		SeriesID: s.id, TenantID: s.tenantID, OccurrenceDate: date,
		DueAt: expiry.DayStart(date, offsetMinutes).Add(time.Duration(s.def.DueMinute) * time.Minute),
		Title: s.def.Title, Description: s.def.Description, Type: s.def.Type, Priority: s.def.Priority,
		AssigneeID: s.def.AssigneeID, AssignedBy: s.createdBy,
		ReviewRequired: s.def.ReviewRequired, ReviewerID: s.def.ReviewerID, At: now.UTC(),
	})
	return true
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// ID returns the series id.
func (s *Series) ID() ID { return s.id }

// TenantID returns the owning company.
func (s *Series) TenantID() tenancy.ID { return s.tenantID }

// Definition returns what the series raises and when.
func (s *Series) Definition() Definition { return s.def }

// CreatedBy returns the member who made it; its tasks are assigned by this member.
func (s *Series) CreatedBy() string { return s.createdBy }

// CreatedAt returns when it was made.
func (s *Series) CreatedAt() time.Time { return s.createdAt }

// Version is the stored row's write count when it was read.
func (s *Series) Version() int64 { return s.version }

// NextOn returns the date of the next occurrence.
func (s *Series) NextOn() time.Time { return s.nextOn }

// Active reports whether it raises occurrences.
func (s *Series) Active() bool { return s.active }

// PausedAt returns when it was paused, zero when active.
func (s *Series) PausedAt() time.Time { return s.pausedAt }

// PausedBy returns who paused it, "" when active.
func (s *Series) PausedBy() string { return s.pausedBy }

// PullEvents hands the raised events to the repository and forgets them.
func (s *Series) PullEvents() []any {
	out := s.events
	s.events = nil
	return out
}

// Snapshot is the stored shape of a series.
type Snapshot struct {
	ID         ID
	TenantID   tenancy.ID
	Definition Definition
	CreatedBy  string
	CreatedAt  time.Time
	Version    int64
	NextOn     time.Time
	Active     bool
	PausedAt   time.Time
	PausedBy   string
}

// UnmarshalFromDB rebuilds a stored series without validating it.
func UnmarshalFromDB(s Snapshot) *Series {
	return &Series{
		id: s.ID, tenantID: s.TenantID, def: s.Definition, createdBy: s.CreatedBy, createdAt: s.CreatedAt, version: s.Version,
		nextOn: s.NextOn, active: s.Active, pausedAt: s.PausedAt, pausedBy: s.PausedBy,
	}
}
