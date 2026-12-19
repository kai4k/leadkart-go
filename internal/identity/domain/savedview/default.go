package savedview

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Default is which view one member opens a list with: one row per member per list, so there
// is never a second default.
type Default struct {
	tenantID  tenant.ID
	owner     membership.ID
	listKey   string
	viewID    ID
	updatedAt time.Time
}

// NewDefault creates the member's row for a list, with nothing chosen.
func NewDefault(tenantID tenant.ID, owner membership.ID, listKey string, now time.Time) *Default {
	return &Default{tenantID: tenantID, owner: owner, listKey: listKey, updatedAt: now}
}

// UnmarshalDefaultFromDB rehydrates a stored row.
func UnmarshalDefaultFromDB(tenantID tenant.ID, owner membership.ID, listKey string, viewID ID, updatedAt time.Time) *Default {
	return &Default{tenantID: tenantID, owner: owner, listKey: listKey, viewID: viewID, updatedAt: updatedAt}
}

// TenantID returns the company.
func (d *Default) TenantID() tenant.ID { return d.tenantID }

// Owner returns whose default it is.
func (d *Default) Owner() membership.ID { return d.owner }

// ListKey returns the list.
func (d *Default) ListKey() string { return d.listKey }

// ViewID returns the chosen view, empty when cleared.
func (d *Default) ViewID() ID { return d.viewID }

// UpdatedAt returns when it last changed.
func (d *Default) UpdatedAt() time.Time { return d.updatedAt }

// Choose makes viewID the default. The caller has checked the member can see it.
func (d *Default) Choose(viewID ID, now time.Time) bool {
	if d.viewID == viewID {
		return false
	}
	d.viewID, d.updatedAt = viewID, now
	return true
}

// Clear leaves the list with no default.
func (d *Default) Clear(now time.Time) bool { return d.Choose("", now) }
