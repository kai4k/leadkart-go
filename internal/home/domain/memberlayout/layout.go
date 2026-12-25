// Package memberlayout is a member's own arrangement of the widgets of one Home kind.
package memberlayout

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Bounds of a layout.
const (
	MaxLanes  = 4
	MaxCards  = 12
	MaxHidden = 48
)

// The codes a refused layout answers, per field.
const (
	CodeTooMany    = "too_many"
	CodeInvalidKey = "invalid_key"
	CodeDuplicate  = "duplicate"
)

// ErrVersionConflict is a save over a layout that changed since it was read.
var ErrVersionConflict = errors.New("home layout: changed since it was read")

// ValidationError names each refused field.
type ValidationError struct{ Fields map[string][]string }

func (e *ValidationError) Error() string { return fmt.Sprintf("home layout: invalid %v", e.Fields) }

var keyRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// Layout is which widgets sit in which lane and which are hidden. Unknown keys are kept: the
// web may hold cards this server does not compute. Reset means "the default board".
type Layout struct {
	Lanes  [][]string `json:"lanes"`
	Hidden []string   `json:"hidden"`
	Reset  bool       `json:"reset"`
}

// Listed reports whether a lane holds the widget.
func (l Layout) Listed(key string) bool {
	return slices.ContainsFunc(l.Lanes, func(lane []string) bool { return slices.Contains(lane, key) })
}

func (l Layout) validate() error {
	bad := map[string][]string{}
	add := func(field, code string) { bad[field] = []string{code} }
	if len(l.Lanes) > MaxLanes {
		add("lanes", CodeTooMany)
	}
	if len(l.Hidden) > MaxHidden {
		add("hidden", CodeTooMany)
	}
	keys := func(field string, list []string, seen map[string]bool) {
		for i, k := range list {
			switch {
			case !keyRE.MatchString(k):
				add(fmt.Sprintf("%s[%d]", field, i), CodeInvalidKey)
			case seen[k]:
				add(fmt.Sprintf("%s[%d]", field, i), CodeDuplicate)
			}
			seen[k] = true
		}
	}
	if len(bad) == 0 {
		placed := map[string]bool{}
		for i, lane := range l.Lanes {
			field := fmt.Sprintf("lanes[%d]", i)
			if len(lane) > MaxCards {
				add(field, CodeTooMany)
				continue
			}
			keys(field, lane, placed)
		}
		keys("hidden", l.Hidden, map[string]bool{})
	}
	if len(bad) > 0 {
		return &ValidationError{Fields: bad}
	}
	return nil
}

// MemberLayout is the stored layout of one member and Home kind; version 0 is not stored yet.
type MemberLayout struct {
	tenantID  tenancy.ID
	member    string
	kind      string
	layout    Layout
	version   int64
	updatedAt time.Time
}

// NewMemberLayout is the layout of a member who has saved none: the default board.
func NewMemberLayout(tenantID tenancy.ID, member, kind string) (*MemberLayout, error) {
	if member == "" || kind == "" {
		return nil, errors.New("member layout: member and kind are required")
	}
	return &MemberLayout{tenantID: tenantID, member: member, kind: kind, layout: Layout{Reset: true}}, nil
}

// UnmarshalMemberLayoutFromDB rebuilds a stored layout (repository only).
func UnmarshalMemberLayoutFromDB(tenantID tenancy.ID, member, kind string, l Layout, version int64, updatedAt time.Time) *MemberLayout {
	return &MemberLayout{tenantID: tenantID, member: member, kind: kind, layout: l, version: version, updatedAt: updatedAt}
}

// Replace saves a new arrangement over the version the member read.
func (m *MemberLayout) Replace(l Layout, expectedVersion int64, now time.Time) error {
	if err := l.validate(); err != nil {
		return err
	}
	if expectedVersion != m.version {
		return ErrVersionConflict
	}
	l.Reset = false
	m.layout, m.version, m.updatedAt = l, m.version+1, now
	return nil
}

// Reset returns to the default board; it is stored, never deleted.
func (m *MemberLayout) Reset(now time.Time) {
	m.layout, m.version, m.updatedAt = Layout{Reset: true}, m.version+1, now
}

// TenantID is the company the layout belongs to.
func (m *MemberLayout) TenantID() tenancy.ID { return m.tenantID }

// MembershipID is whose layout it is.
func (m *MemberLayout) MembershipID() string { return m.member }

// Kind is the Home it arranges.
func (m *MemberLayout) Kind() string { return m.kind }

// Layout is the arrangement.
func (m *MemberLayout) Layout() Layout { return m.layout }

// Version counts the saves.
func (m *MemberLayout) Version() int64 { return m.version }

// UpdatedAt is when it was last saved.
func (m *MemberLayout) UpdatedAt() time.Time { return m.updatedAt }

// Repository stores layouts.
type Repository interface {
	// GetByKeys answers the stored layout, or NewMemberLayout when the member has saved none.
	GetByKeys(ctx context.Context, tenantID tenancy.ID, member, kind string) (*MemberLayout, error)
	// UpdateByID runs mutate on the locked layout and saves it; a concurrent first save is
	// ErrVersionConflict.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, member, kind string, mutate func(*MemberLayout) error) error
}
