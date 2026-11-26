package workitemtest

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

type ownerKey struct {
	tenant tenant.ID
	lead   string
}

type ownerMark struct {
	assignee string
	at       time.Time
}

// FakeLeadOwnership is the in-memory [workitem.LeadOwnerTracker]. Single-test-owner, like every
// fake here: no synchronisation.
type FakeLeadOwnership struct {
	marks map[ownerKey]ownerMark
}

// NewFakeLeadOwnership returns an empty watermark store.
func NewFakeLeadOwnership() *FakeLeadOwnership {
	return &FakeLeadOwnership{marks: map[ownerKey]ownerMark{}}
}

var _ workitem.LeadOwnerTracker = (*FakeLeadOwnership)(nil)

// Advance mirrors the adapter: the newest assignment wins, a tie keeps the recorded holder.
func (f *FakeLeadOwnership) Advance(_ context.Context, tenantID tenant.ID, leadID, assignee string, at time.Time) (string, error) {
	k := ownerKey{tenantID, leadID}
	if cur, ok := f.marks[k]; ok && !cur.at.Before(at) {
		return cur.assignee, nil
	}
	f.marks[k] = ownerMark{assignee: assignee, at: at}
	return assignee, nil
}
