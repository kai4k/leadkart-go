// Package dailyreport is a member's account of one business day and their manager's verdict on it.
package dailyreport

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ID identifies a report.
type ID string

// State is where the report stands.
type State string

// The states; AnyState filters nothing.
const (
	AnyState  State = ""
	Draft     State = "draft"
	Submitted State = "submitted"
	Approved  State = "approved"
	Returned  State = "returned"
)

// The limits of the text fields and of how late a day may be reported.
const (
	MaxNotes    = 4000
	MaxPlan     = 2000
	MaxComment  = 1000
	BackfillDay = 7
)

// ErrNotFound is a missing or unreadable record.
var ErrNotFound = errors.New("daily report: not found")

// The other refusals.
var (
	ErrExists         = errors.New("daily report: this day already has a report")
	ErrNotEditable    = errors.New("daily report: only a draft or returned report can change")
	ErrNotSubmitted   = errors.New("daily report: not submitted")
	ErrDateOutOfRange = errors.New("daily report: the date is outside the reporting window")
	ErrReportsOff     = errors.New("daily report: daily reports are switched off")
	ErrSelfDecision   = errors.New("daily report: nobody decides their own report")
	ErrNotes          = errors.New("daily report: notes too long")
	ErrPlan           = errors.New("daily report: plan too long")
	ErrComment        = errors.New("daily report: a comment of at most 1000 characters is required to return")
	ErrCounts         = errors.New("daily report: the day's figures are unavailable")
)

// The review outcomes.
const (
	OutcomeApproved = "approved"
	OutcomeReturned = "returned"
)

// Review is one verdict; the report keeps every one.
type Review struct {
	Outcome string    `json:"outcome"`
	Comment string    `json:"comment,omitempty"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

// Snapshot is the report's stored shape.
type Snapshot struct {
	ID           ID
	TenantID     tenancy.ID
	Member       string
	BusinessDate time.Time
	Notes        string
	Plan         string
	State        State
	SubmittedAt  time.Time
	Counts       *Counts // as they stood at the last submission
	Reviews      []Review
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Report is the aggregate.
type Report struct {
	s      Snapshot
	events []any
}

// New opens a draft for a day within the last BackfillDay days.
func New(id ID, tenantID tenancy.ID, member string, date, businessDay time.Time, notes, plan string, now time.Time) (*Report, error) {
	if date.After(businessDay) || date.Before(businessDay.AddDate(0, 0, -BackfillDay)) {
		return nil, ErrDateOutOfRange
	}
	r := &Report{s: Snapshot{
		ID: id, TenantID: tenantID, Member: member, BusinessDate: date, State: Draft, CreatedAt: now.UTC(),
	}}
	return r, r.Edit(notes, plan, now)
}

// UnmarshalFromDB rebuilds a stored report.
func UnmarshalFromDB(s Snapshot) *Report { return &Report{s: s} }

// Snapshot returns the report's state.
func (r *Report) Snapshot() Snapshot {
	s := r.s
	s.Reviews = slices.Clone(s.Reviews)
	return s
}

// PullEvents returns and forgets the raised events.
func (r *Report) PullEvents() []any {
	e := r.events
	r.events = nil
	return e
}

func (r *Report) editable() bool { return r.s.State == Draft || r.s.State == Returned }

// Edit changes the text of a draft or returned report.
func (r *Report) Edit(notes, plan string, now time.Time) error {
	if !r.editable() {
		return ErrNotEditable
	}
	notes, plan = strings.TrimSpace(notes), strings.TrimSpace(plan)
	if utf8.RuneCountInString(notes) > MaxNotes {
		return ErrNotes
	}
	if utf8.RuneCountInString(plan) > MaxPlan {
		return ErrPlan
	}
	r.s.Notes, r.s.Plan, r.s.UpdatedAt = notes, plan, now.UTC()
	return nil
}

// Submit sends the report for review with the day's figures as they stand.
func (r *Report) Submit(counts Counts, manager string, now time.Time) error {
	if !r.editable() {
		return ErrNotEditable
	}
	now = now.UTC()
	r.s.State, r.s.SubmittedAt, r.s.UpdatedAt, r.s.Counts = Submitted, now, now, &counts
	r.events = append(r.events, SubmittedEvent{
		TenantID: r.s.TenantID, ID: r.s.ID, Member: r.s.Member, Date: r.s.BusinessDate, Manager: manager, At: now,
	})
	return nil
}

// Approve accepts a submitted report.
func (r *Report) Approve(by, comment string, now time.Time) error {
	comment, err := r.review(by, comment, OutcomeApproved, Approved, now)
	if err != nil {
		return err
	}
	r.events = append(r.events, ApprovedEvent{
		TenantID: r.s.TenantID, ID: r.s.ID, Member: r.s.Member, Date: r.s.BusinessDate, By: by, Comment: comment, At: now.UTC(),
	})
	return nil
}

// Return sends a submitted report back with the reason.
func (r *Report) Return(by, comment string, now time.Time) error {
	if strings.TrimSpace(comment) == "" {
		return ErrComment
	}
	comment, err := r.review(by, comment, OutcomeReturned, Returned, now)
	if err != nil {
		return err
	}
	r.events = append(r.events, ReturnedEvent{
		TenantID: r.s.TenantID, ID: r.s.ID, Member: r.s.Member, Date: r.s.BusinessDate, By: by, Comment: comment, At: now.UTC(),
	})
	return nil
}

func (r *Report) review(by, comment, outcome string, next State, now time.Time) (string, error) {
	comment = strings.TrimSpace(comment)
	switch {
	case by == r.s.Member:
		return "", ErrSelfDecision
	case r.s.State != Submitted:
		return "", ErrNotSubmitted
	case utf8.RuneCountInString(comment) > MaxComment:
		return "", ErrComment
	}
	r.s.State, r.s.UpdatedAt = next, now.UTC()
	r.s.Reviews = append(r.s.Reviews, Review{Outcome: outcome, Comment: comment, By: by, At: now.UTC()})
	return comment, nil
}

// SubmittedEvent is raised when a report is sent for review.
type SubmittedEvent struct {
	TenantID tenancy.ID
	ID       ID
	Member   string
	Date     time.Time
	Manager  string
	At       time.Time
}

// ApprovedEvent is raised when a report is accepted.
type ApprovedEvent struct {
	TenantID tenancy.ID
	ID       ID
	Member   string
	Date     time.Time
	By       string
	Comment  string
	At       time.Time
}

// ReturnedEvent is raised when a report is sent back.
type ReturnedEvent ApprovedEvent

// Repository stores reports. Add answers ErrExists for a second report of one day.
type Repository interface {
	Add(ctx context.Context, r *Report) error
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Report, error)
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Report) (bool, error)) error
}

// DueEvent says a member's report for the day is due and not sent.
type DueEvent struct {
	TenantID tenancy.ID
	Member   string
	Date     time.Time
	At       time.Time
}
