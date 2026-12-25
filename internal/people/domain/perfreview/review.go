// Package perfreview is a manager's monthly review of one member.
package perfreview

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ID identifies a review.
type ID string

// State is where the review stands.
type State string

// The states; AnyState filters nothing. A draft is the writer's alone.
const (
	AnyState     State = ""
	Draft        State = "draft"
	Shared       State = "shared"
	Acknowledged State = "acknowledged"
)

// The limits of the text fields.
const (
	MaxText       = 4000
	MaxAckComment = 1000
)

// ErrNotFound is a missing or unreadable record.
var ErrNotFound = errors.New("performance review: not found")

// The other refusals.
var (
	ErrExists         = errors.New("performance review: this member already has a review for this month")
	ErrAcknowledged   = errors.New("performance review: an acknowledged review does not change")
	ErrPeriodInFuture = errors.New("performance review: the month has not begun")
	ErrSelfDecision   = errors.New("performance review: nobody reviews themselves")
	ErrNotReviewer    = errors.New("performance review: only its reviewer changes a review")
)

// FieldError is a value the review refuses.
type FieldError struct{ Field string }

func (e FieldError) Error() string { return "performance review: invalid " + e.Field }

// Content is what the reviewer writes.
type Content struct {
	Rating       *int // 1 to 5; nil when not rated
	Strengths    string
	Improvements string
	Goals        string
	ManagerNote  string // never shown to the member
}

// Snapshot is the review's stored shape.
type Snapshot struct {
	ID             ID
	TenantID       tenancy.ID
	Member         string
	PeriodMonth    time.Time // the first of the month
	Reviewer       string
	Content        Content
	State          State
	SharedAt       time.Time
	AmendedAt      time.Time // zero unless changed after it was shared
	AcknowledgedAt time.Time
	AckComment     string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// HiddenFrom says that viewer may not read the review at all: a draft is its reviewer's alone.
func (s Snapshot) HiddenFrom(viewer string) bool { return s.State == Draft && s.Reviewer != viewer }

// Review is the aggregate.
type Review struct {
	s      Snapshot
	events []any
}

// New opens a draft for the current or a past month.
func New(id ID, tenantID tenancy.ID, member, reviewer string, month, businessDay time.Time, content Content, now time.Time) (*Review, error) {
	if reviewer == member {
		return nil, ErrSelfDecision
	}
	month = time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	if month.After(businessDay) {
		return nil, ErrPeriodInFuture
	}
	r := &Review{s: Snapshot{
		ID: id, TenantID: tenantID, Member: member, Reviewer: reviewer, PeriodMonth: month, State: Draft, CreatedAt: now.UTC(),
	}}
	return r, r.Edit(content, now)
}

// UnmarshalFromDB rebuilds a stored review.
func UnmarshalFromDB(s Snapshot) *Review { return &Review{s: s} }

// Snapshot returns the review's state.
func (r *Review) Snapshot() Snapshot { return r.s }

// PullEvents returns and forgets the raised events.
func (r *Review) PullEvents() []any {
	e := r.events
	r.events = nil
	return e
}

// WritableBy refuses everyone but the reviewer, so the review is never misattributed.
func (r *Review) WritableBy(actor string) error {
	switch {
	case r.s.HiddenFrom(actor):
		return ErrNotFound
	case r.s.Reviewer != actor:
		return ErrNotReviewer
	}
	return nil
}

// Edit replaces the content; a shared review is marked amended.
func (r *Review) Edit(c Content, now time.Time) error {
	if r.s.State == Acknowledged {
		return ErrAcknowledged
	}
	if c.Rating != nil && (*c.Rating < 1 || *c.Rating > 5) {
		return FieldError{"rating"}
	}
	for _, f := range []struct {
		name string
		text *string
	}{{"strengths", &c.Strengths}, {"improvements", &c.Improvements}, {"goals", &c.Goals}, {"manager_note", &c.ManagerNote}} {
		*f.text = strings.TrimSpace(*f.text)
		if utf8.RuneCountInString(*f.text) > MaxText {
			return FieldError{f.name}
		}
	}
	r.s.Content, r.s.UpdatedAt = c, now.UTC()
	if r.s.State == Shared {
		r.s.AmendedAt = now.UTC()
	}
	return nil
}

// Share shows the draft to the member; sharing twice changes nothing.
func (r *Review) Share(now time.Time) (bool, error) {
	switch r.s.State {
	case Acknowledged:
		return false, ErrAcknowledged
	case Shared:
		return false, nil
	}
	r.s.State, r.s.SharedAt, r.s.UpdatedAt = Shared, now.UTC(), now.UTC()
	r.events = append(r.events, SharedEvent{r.fact(now)})
	return true, nil
}

// Acknowledge records that the member has read a shared review.
func (r *Review) Acknowledge(by, comment string, now time.Time) error {
	comment = strings.TrimSpace(comment)
	switch {
	case by != r.s.Member || r.s.State == Draft:
		return ErrNotFound
	case r.s.State == Acknowledged:
		return ErrAcknowledged
	case utf8.RuneCountInString(comment) > MaxAckComment:
		return FieldError{"comment"}
	}
	r.s.State, r.s.AcknowledgedAt, r.s.AckComment, r.s.UpdatedAt = Acknowledged, now.UTC(), comment, now.UTC()
	r.events = append(r.events, AcknowledgedEvent{r.fact(now)})
	return nil
}

// Fact is what both events carry.
type Fact struct {
	TenantID tenancy.ID
	ID       ID
	Member   string
	Reviewer string
	Month    time.Time
	At       time.Time
}

func (r *Review) fact(now time.Time) Fact {
	return Fact{TenantID: r.s.TenantID, ID: r.s.ID, Member: r.s.Member, Reviewer: r.s.Reviewer, Month: r.s.PeriodMonth, At: now.UTC()}
}

// SharedEvent says the member may now read the review.
type SharedEvent struct{ Fact }

// AcknowledgedEvent says the member has read it.
type AcknowledgedEvent struct{ Fact }

// Repository stores reviews. Add answers ErrExists for a second review of one month.
type Repository interface {
	Add(ctx context.Context, r *Review) error
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Review, error)
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Review) (bool, error)) error
}
