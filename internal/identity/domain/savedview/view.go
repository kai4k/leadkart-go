// Package savedview is a member's saved list view: the filters, sort, layout and columns of
// one list under a name, private or shared with the owner's reporting subtree. Views are
// archived, never deleted.
package savedview

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ID identifies a saved view.
type ID string

// IsZero reports whether the id is empty.
func (id ID) IsZero() bool { return id == "" }

// String returns the id.
func (id ID) String() string { return string(id) }

// Visibility is who reads a view besides its owner.
type Visibility string

// Private is the owner alone; Team is everyone in the owner's reporting subtree.
const (
	Private Visibility = "private"
	Team    Visibility = "team"
)

func parseVisibility(s string) (Visibility, error) {
	if v := Visibility(s); v == Private || v == Team {
		return v, nil
	}
	return "", ErrInvalidVisibility
}

const (
	// MaxLivePerList bounds one member's live views of one list.
	MaxLivePerList = 50
	// MaxNameLength bounds a view's name, in characters.
	MaxNameLength = 60
)

// View is one saved view.
type View struct {
	id         ID
	tenantID   tenancy.ID
	owner      memberid.ID
	listKey    string
	name       string
	visibility Visibility
	payload    []byte
	alerts     bool
	archivedAt time.Time
	createdAt  time.Time
	updatedAt  time.Time
}

// NewParams is the input of [New].
type NewParams struct {
	ID         ID
	TenantID   tenancy.ID
	Owner      memberid.ID
	Lists      Lists
	ListKey    string
	Name       string
	Visibility string
	Payload    Payload
	// Alerts asks to be told about new rows that match the view.
	Alerts bool
	// LiveCount is how many live views of the list the owner already has.
	LiveCount int
	Now       time.Time
}

// New validates and creates a view.
func New(p NewParams) (*View, error) {
	if p.ID.IsZero() || p.TenantID == "" || p.Owner == "" {
		return nil, errors.New("savedview: id, tenant and owner are required")
	}
	list, ok := p.Lists[p.ListKey]
	if !ok {
		return nil, ErrUnknownList
	}
	name, err := parseName(p.Name)
	if err != nil {
		return nil, err
	}
	visibility, err := parseVisibility(p.Visibility)
	if err != nil {
		return nil, err
	}
	err = p.Payload.validate(list)
	if err != nil {
		return nil, err
	}
	if p.Alerts && !list.Alertable {
		return nil, ErrNotAlertable
	}
	if p.LiveCount >= MaxLivePerList {
		return nil, ErrTooManyViews
	}
	return &View{
		id: p.ID, tenantID: p.TenantID, owner: p.Owner, listKey: p.ListKey, name: name,
		visibility: visibility, payload: p.Payload.JSON, alerts: p.Alerts, createdAt: p.Now, updatedAt: p.Now,
	}, nil
}

func parseName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || utf8.RuneCountInString(name) > MaxNameLength || humantext.Check("name", name) != nil {
		return "", ErrInvalidName
	}
	return name, nil
}

// Snapshot is a stored view, as [UnmarshalFromDB] takes it.
type Snapshot struct {
	ID         ID
	TenantID   tenancy.ID
	Owner      memberid.ID
	ListKey    string
	Name       string
	Visibility Visibility
	Payload    []byte
	Alerts     bool
	ArchivedAt time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// UnmarshalFromDB rehydrates a stored view; it validates nothing.
func UnmarshalFromDB(s Snapshot) *View {
	return &View{
		id: s.ID, tenantID: s.TenantID, owner: s.Owner, listKey: s.ListKey, name: s.Name,
		visibility: s.Visibility, payload: s.Payload, alerts: s.Alerts, archivedAt: s.ArchivedAt,
		createdAt: s.CreatedAt, updatedAt: s.UpdatedAt,
	}
}

// ID returns the view's id.
func (v *View) ID() ID { return v.id }

// TenantID returns the company.
func (v *View) TenantID() tenancy.ID { return v.tenantID }

// Owner returns who saved it.
func (v *View) Owner() memberid.ID { return v.owner }

// ListKey returns the list it is a view of.
func (v *View) ListKey() string { return v.listKey }

// Name returns the name.
func (v *View) Name() string { return v.name }

// Visibility returns who reads it.
func (v *View) Visibility() Visibility { return v.visibility }

// Payload returns the stored filters, sort, layout and columns.
func (v *View) Payload() []byte { return v.payload }

// Alerts reports whether the owner is told about new matching rows.
func (v *View) Alerts() bool { return v.alerts }

// IsArchived reports whether it was archived.
func (v *View) IsArchived() bool { return !v.archivedAt.IsZero() }

// ArchivedAt returns when it was archived, zero while live.
func (v *View) ArchivedAt() time.Time { return v.archivedAt }

// CreatedAt returns when it was saved.
func (v *View) CreatedAt() time.Time { return v.createdAt }

// UpdatedAt returns when it last changed.
func (v *View) UpdatedAt() time.Time { return v.updatedAt }

// Rename changes the name.
func (v *View) Rename(raw string, now time.Time) (bool, error) {
	if v.IsArchived() {
		return false, ErrNotFound
	}
	name, err := parseName(raw)
	if err != nil || name == v.name {
		return false, err
	}
	v.name, v.updatedAt = name, now
	return true, nil
}

// ChangePayload replaces the payload.
func (v *View) ChangePayload(lists Lists, p Payload, now time.Time) (bool, error) {
	if v.IsArchived() {
		return false, ErrNotFound
	}
	list, ok := lists[v.listKey]
	if !ok {
		return false, ErrUnknownList
	}
	err := p.validate(list)
	if err != nil {
		return false, err
	}
	v.payload, v.updatedAt = p.JSON, now
	return true, nil
}

// ChangeAlerts turns the view's alerts on or off.
func (v *View) ChangeAlerts(lists Lists, on bool, now time.Time) (bool, error) {
	if v.IsArchived() {
		return false, ErrNotFound
	}
	if on && !lists[v.listKey].Alertable {
		return false, ErrNotAlertable
	}
	if on == v.alerts {
		return false, nil
	}
	v.alerts, v.updatedAt = on, now
	return true, nil
}

// ChangeVisibility shares or unshares by its wire value.
func (v *View) ChangeVisibility(raw string, now time.Time) (bool, error) {
	if v.IsArchived() {
		return false, ErrNotFound
	}
	to, err := parseVisibility(raw)
	if err != nil || to == v.visibility {
		return false, err
	}
	v.visibility, v.updatedAt = to, now
	return true, nil
}

// Share shows the view to the owner's reporting subtree.
func (v *View) Share(now time.Time) bool {
	changed, err := v.ChangeVisibility(string(Team), now)
	return changed && err == nil
}

// Unshare makes the view the owner's alone.
func (v *View) Unshare(now time.Time) bool {
	changed, err := v.ChangeVisibility(string(Private), now)
	return changed && err == nil
}

// Archive retires the view; it reports false when already archived.
func (v *View) Archive(now time.Time) bool {
	if v.IsArchived() {
		return false
	}
	v.archivedAt, v.updatedAt = now, now
	return true
}

// VisibleTo reports whether member reads the view: it is theirs, or it is shared to the team and
// its owner is one of the managers above them. Archived views are read by nobody.
func (v *View) VisibleTo(member memberid.ID, managers []memberid.ID) bool {
	if v.IsArchived() {
		return false
	}
	return v.owner == member || (v.visibility == Team && slices.Contains(managers, v.owner))
}
