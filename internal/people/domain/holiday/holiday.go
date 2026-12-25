// Package holiday is one day of a company's holiday calendar.
package holiday

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ID identifies a holiday.
type ID string

// Kind says whether the day is off for everyone (public) or by choice (optional).
type Kind string

const (
	// Public is off for everyone.
	Public Kind = "public"
	// Optional is off by choice.
	Optional Kind = "optional"
)

const (
	maxName   = 120
	maxReason = 500
)

// ErrNotFound says no such holiday in the company.
var ErrNotFound = errors.New("holiday: not found")

// Refusals of a holiday change.
var (
	ErrDateTaken      = errors.New("holiday: date already has an active holiday")
	ErrName           = errors.New("holiday: name must be 1 to 120 characters")
	ErrKind           = errors.New("holiday: kind must be public or optional")
	ErrReason         = errors.New("holiday: reason must be 1 to 500 characters")
	ErrDateRequired   = errors.New("holiday: date required")
	ErrTenantRequired = errors.New("holiday: tenant id required")
)

// Change names what happened to a holiday.
type Change string

// The changes a holiday goes through.
const (
	Added       Change = "added"
	Renamed     Change = "renamed"
	Deactivated Change = "deactivated"
	Reactivated Change = "reactivated"
)

// Changed is the event of one holiday change.
type Changed struct {
	TenantID tenancy.ID
	ID       ID
	OnDate   time.Time
	Change   Change
	At       time.Time
}

// Snapshot is the stored form.
type Snapshot struct {
	ID       ID
	TenantID tenancy.ID
	// OnDate is a calendar date (UTC midnight).
	OnDate             time.Time
	Name               string
	Kind               Kind
	Active             bool
	DeactivationReason string
}

// Holiday is the aggregate.
type Holiday struct {
	s      Snapshot
	events []Changed
}

// New adds an active holiday.
func New(id ID, tenantID tenancy.ID, onDate time.Time, name string, kind Kind, now time.Time) (*Holiday, error) {
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	if onDate.IsZero() {
		return nil, ErrDateRequired
	}
	name, err := text(name, maxName, ErrName)
	if err != nil {
		return nil, err
	}
	if kind != Public && kind != Optional {
		return nil, ErrKind
	}
	h := &Holiday{s: Snapshot{ID: id, TenantID: tenantID, OnDate: onDate, Name: name, Kind: kind, Active: true}}
	h.record(Added, now)
	return h, nil
}

// UnmarshalFromDB rehydrates without validating.
func UnmarshalFromDB(s Snapshot) *Holiday { return &Holiday{s: s} }

// Snapshot returns the holiday's state.
func (h *Holiday) Snapshot() Snapshot { return h.s }

// PullEvents drains the recorded events.
func (h *Holiday) PullEvents() []Changed {
	out := h.events
	h.events = nil
	return out
}

// Rename changes the name; the same name moves nothing.
func (h *Holiday) Rename(name string, now time.Time) (bool, error) {
	name, err := text(name, maxName, ErrName)
	if err != nil || name == h.s.Name {
		return false, err
	}
	h.s.Name = name
	h.record(Renamed, now)
	return true, nil
}

// Deactivate takes the day out of the calendar, keeping it with its reason.
func (h *Holiday) Deactivate(reason string, now time.Time) (bool, error) {
	reason, err := text(reason, maxReason, ErrReason)
	if err != nil || !h.s.Active {
		return false, err
	}
	h.s.Active, h.s.DeactivationReason = false, reason
	h.record(Deactivated, now)
	return true, nil
}

// Reactivate puts the day back.
func (h *Holiday) Reactivate(now time.Time) bool {
	if h.s.Active {
		return false
	}
	h.s.Active, h.s.DeactivationReason = true, ""
	h.record(Reactivated, now)
	return true
}

func (h *Holiday) record(c Change, now time.Time) {
	h.events = append(h.events, Changed{TenantID: h.s.TenantID, ID: h.s.ID, OnDate: h.s.OnDate, Change: c, At: now.UTC()})
}

func text(raw string, limit int, refusal error) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" || utf8.RuneCountInString(v) > limit {
		return "", refusal
	}
	return v, nil
}

// Repository stores holidays.
type Repository interface {
	// Add answers [ErrDateTaken] when the date already has an active holiday.
	Add(ctx context.Context, h *Holiday) error
	// UpdateByID answers [ErrNotFound] and [ErrDateTaken].
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Holiday) (bool, error)) error
}

// PublicNames is the days off for everyone in hs, by date (YYYY-MM-DD).
func PublicNames(hs []*Holiday) map[string]string {
	out := map[string]string{}
	for _, h := range hs {
		if s := h.Snapshot(); s.Active && s.Kind == Public {
			out[s.OnDate.Format(time.DateOnly)] = s.Name
		}
	}
	return out
}
