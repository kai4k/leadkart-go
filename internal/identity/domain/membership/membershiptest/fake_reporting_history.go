package membershiptest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// FakeReportingHistory is the in-memory [membership.ReportingHistory]. Single-test-owner, like
// [FakeRepository]: each test builds its own.
type FakeReportingHistory struct {
	rows []membership.ReportingChange
}

// NewFakeReportingHistory returns an empty history.
func NewFakeReportingHistory() *FakeReportingHistory { return &FakeReportingHistory{} }

var _ membership.ReportingHistory = (*FakeReportingHistory)(nil)

// Append stores the rows in order, giving each a sortable UUID id (the shape a real cursor carries).
func (f *FakeReportingHistory) Append(_ context.Context, changes ...membership.ReportingChange) error {
	for _, c := range changes {
		c.ID = fmt.Sprintf("00000000-0000-7000-8000-%012d", len(f.rows)+1)
		f.rows = append(f.rows, c)
	}
	return nil
}

// ListForMember returns the member's rows newest first, past the keyset boundary.
func (f *FakeReportingHistory) ListForMember(_ context.Context, tenantID tenancy.ID, id memberid.ID, beforeAt time.Time, beforeID string, limit int) ([]membership.ReportingChange, error) {
	var out []membership.ReportingChange
	for _, r := range f.rows {
		if r.TenantID != tenantID || r.MembershipID != id {
			continue
		}
		if r.ChangedAt.After(beforeAt) || (r.ChangedAt.Equal(beforeAt) && r.ID >= beforeID) {
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b membership.ReportingChange) int {
		if c := b.ChangedAt.Compare(a.ChangedAt); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// All returns every stored row in append order (test inspection).
func (f *FakeReportingHistory) All() []membership.ReportingChange { return slices.Clone(f.rows) }
