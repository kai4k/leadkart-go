package jobs

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// RefreshDirectory is the point reads one member's custody refresh needs.
type RefreshDirectory interface {
	// IsActiveMember is whether memberID is an active member of the company.
	IsActiveMember(ctx context.Context, tenantID tenancy.ID, memberID string) (bool, error)
	// EffectiveManager is the nearest active member above memberID ("" when nobody is).
	EffectiveManager(ctx context.Context, tenantID tenancy.ID, memberID string) (string, error)
}

// CustodyRefresher keeps the custody projection (see the note on responsible_membership_id above)
// current for ONE member at the moment they leave or return, so the reminder reads never need a
// fallback walk for a leaver the hourly sweep has not reached yet. The sweep stays as the repair for
// what an event cannot see (a manager's own change of manager).
//
// It converges on the directory's CURRENT truth rather than trusting the event that triggered it, so
// a redelivered or reordered event writes the same answer.
type CustodyRefresher struct {
	store CustodyStore
	dir   RefreshDirectory
}

// NewCustodyRefresher wires the refresher. Both arguments are required.
func NewCustodyRefresher(store CustodyStore, dir RefreshDirectory) CustodyRefresher {
	if store == nil || dir == nil {
		panic("jobs: NewCustodyRefresher store and directory required")
	}
	return CustodyRefresher{store: store, dir: dir}
}

// Refresh writes the stand-in of memberID's pending reminders: "" while the member is active, else
// their effective manager. It reports how many reminders changed.
func (r CustodyRefresher) Refresh(ctx context.Context, tenantID tenant.ID, memberID string) (int, error) {
	active, err := r.dir.IsActiveMember(ctx, tenancy.ID(tenantID), memberID)
	if err != nil {
		return 0, fmt.Errorf("crm custody refresh: is %s active: %w", memberID, err)
	}
	want := ""
	if !active {
		if want, err = r.dir.EffectiveManager(ctx, tenancy.ID(tenantID), memberID); err != nil {
			return 0, fmt.Errorf("crm custody refresh: manager of %s: %w", memberID, err)
		}
	}
	n, err := r.store.SetResponsible(ctx, tenantID, memberID, want)
	if err != nil {
		return 0, fmt.Errorf("crm custody refresh: write the stand-in of %s: %w", memberID, err)
	}
	return n, nil
}
