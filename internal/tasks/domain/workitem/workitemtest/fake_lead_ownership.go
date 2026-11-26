package workitemtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

type ownerKey struct {
	tenant tenant.ID
	lead   string
}

type ownerMark struct {
	assignee string
	version  int64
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

// Advance mirrors the adapter: the highest assignment version wins, a tie keeps the recorded holder.
func (f *FakeLeadOwnership) Advance(_ context.Context, tenantID tenant.ID, leadID, assignee string, version int64) (string, error) {
	k := ownerKey{tenantID, leadID}
	if cur, ok := f.marks[k]; ok && cur.version >= version {
		return cur.assignee, nil
	}
	f.marks[k] = ownerMark{assignee: assignee, version: version}
	return assignee, nil
}
