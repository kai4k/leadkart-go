// Package leavetype is one kind of leave a company gives.
package leavetype

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ID identifies a leave type.
type ID string

const (
	maxName = 60
	// maxHalfDays is a year of leave.
	maxHalfDays = 730
)

var codeShape = regexp.MustCompile(`^[A-Z0-9]{1,4}$`)

// ErrNotFound is the refusal that names a missing or inactive type.
var ErrNotFound = errors.New("leave type: not found")

// Refusals of a leave type change.
var (
	ErrCodeTaken      = errors.New("leave type: code already used by an active type")
	ErrNameTaken      = errors.New("leave type: name already used by an active type")
	ErrCode           = errors.New("leave type: code must be 1 to 4 capitals or digits")
	ErrName           = errors.New("leave type: name must be 1 to 60 characters")
	ErrQuota          = errors.New("leave type: yearly quota must be 0 to 730 half days")
	ErrCarryForward   = errors.New("leave type: carry forward must be 0 to 730 half days")
	ErrTenantRequired = errors.New("leave type: tenant id required")
)

// Change names what happened to a leave type.
type Change string

// The changes a leave type goes through.
const (
	Added       Change = "added"
	Updated     Change = "updated"
	Deactivated Change = "deactivated"
	Reactivated Change = "reactivated"
)

// Changed is the event of one leave type change.
type Changed struct {
	TenantID tenancy.ID
	ID       ID
	Change   Change
	At       time.Time
}

// Rules are the editable fields. An unlimited type has no balance check, so no quota or carry.
type Rules struct {
	Code                    string
	Name                    string
	Paid                    bool
	Unlimited               bool
	YearlyQuotaHalfDays     int
	CarryForwardMaxHalfDays int
	HalfDayAllowed          bool
}

// Snapshot is the stored form.
type Snapshot struct {
	ID       ID
	TenantID tenancy.ID
	Rules
	Active bool
}

// Type is the aggregate.
type Type struct {
	s      Snapshot
	events []Changed
}

// New adds an active leave type.
func New(id ID, tenantID tenancy.ID, r Rules, now time.Time) (*Type, error) {
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	r, err := normalize(r)
	if err != nil {
		return nil, err
	}
	t := &Type{s: Snapshot{ID: id, TenantID: tenantID, Rules: r, Active: true}}
	t.recordEvent(Added, now)
	return t, nil
}

// UnmarshalFromDB rehydrates without validating.
func UnmarshalFromDB(s Snapshot) *Type { return &Type{s: s} }

// Snapshot returns the type's state.
func (t *Type) Snapshot() Snapshot { return t.s }

// PullEvents drains the recorded events.
func (t *Type) PullEvents() []Changed {
	out := t.events
	t.events = nil
	return out
}

// Change replaces the rules; the same rules move nothing.
func (t *Type) Change(r Rules, now time.Time) (bool, error) {
	r, err := normalize(r)
	if err != nil || r == t.s.Rules {
		return false, err
	}
	t.s.Rules = r
	t.recordEvent(Updated, now)
	return true, nil
}

// Deactivate stops new applications and grants, keeping the type.
func (t *Type) Deactivate(now time.Time) bool { return t.setActive(false, Deactivated, now) }

// Reactivate puts the type back.
func (t *Type) Reactivate(now time.Time) bool { return t.setActive(true, Reactivated, now) }

func (t *Type) setActive(active bool, c Change, now time.Time) bool {
	if t.s.Active == active {
		return false
	}
	t.s.Active = active
	t.recordEvent(c, now)
	return true
}

func (t *Type) recordEvent(c Change, now time.Time) {
	t.events = append(t.events, Changed{TenantID: t.s.TenantID, ID: t.s.ID, Change: c, At: now.UTC()})
}

func normalize(r Rules) (Rules, error) {
	r.Code, r.Name = strings.TrimSpace(r.Code), strings.TrimSpace(r.Name)
	if r.Unlimited {
		r.YearlyQuotaHalfDays, r.CarryForwardMaxHalfDays = 0, 0
	}
	switch {
	case !codeShape.MatchString(r.Code):
		return r, ErrCode
	case r.Name == "" || utf8.RuneCountInString(r.Name) > maxName:
		return r, ErrName
	case r.YearlyQuotaHalfDays < 0 || r.YearlyQuotaHalfDays > maxHalfDays:
		return r, ErrQuota
	case r.CarryForwardMaxHalfDays < 0 || r.CarryForwardMaxHalfDays > maxHalfDays:
		return r, ErrCarryForward
	}
	return r, nil
}

// Repository stores leave types.
type Repository interface {
	// Add answers [ErrCodeTaken] and [ErrNameTaken].
	Add(ctx context.Context, t *Type) error
	// UpdateByID answers [ErrNotFound], [ErrCodeTaken] and [ErrNameTaken].
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Type) (bool, error)) error
	// GetByID answers [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Type, error)
	// ListAll answers the company's types in code order.
	ListAll(ctx context.Context, tenantID tenancy.ID, activeOnly bool) ([]*Type, error)
}
