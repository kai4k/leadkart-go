// Package approvaltest provides an in-memory [approval.Repository] for handler tests.
package approvaltest

import (
	"cmp"
	"context"
	"slices"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

// FakeRepository is an in-memory [approval.Repository]. Not zero-value-safe: use [NewFakeRepository].
type FakeRepository struct {
	Store         map[approval.ID]*approval.Request
	order         []approval.ID
	DrainedEvents []approval.Event
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: map[approval.ID]*approval.Request{}}
}

var _ approval.Repository = (*FakeRepository)(nil)

// Add stores r, refusing a second pending request on the same subject.
func (f *FakeRepository) Add(_ context.Context, r *approval.Request) error {
	for _, ex := range f.Store {
		if ex.TenantID() == r.TenantID() && ex.State() == approval.StatePending && ex.Kind() == r.Kind() && sameSubject(ex, r) {
			return approval.ErrAlreadyPending
		}
	}
	f.Store[r.ID()] = r
	f.order = append(f.order, r.ID())
	f.DrainedEvents = append(f.DrainedEvents, r.PullEvents()...)
	return nil
}

func sameSubject(a, b *approval.Request) bool {
	if a.Kind() == approval.KindDiscount {
		return a.Subject().QuotationID == b.Subject().QuotationID
	}
	return a.Subject().InvoiceID == b.Subject().InvoiceID
}

// GetByID returns the request or [approval.ErrNotFound].
func (f *FakeRepository) GetByID(_ context.Context, tid tenant.ID, id approval.ID) (*approval.Request, error) {
	r, ok := f.Store[id]
	if !ok || r.TenantID() != tid {
		return nil, approval.ErrNotFound
	}
	return r, nil
}

// UpdateByID runs mutator on the stored request.
func (f *FakeRepository) UpdateByID(ctx context.Context, tid tenant.ID, id approval.ID, mutator func(*approval.Request) (bool, error)) error {
	r, err := f.GetByID(ctx, tid, id)
	if err != nil {
		return err
	}
	ok, err := mutator(r)
	if err != nil {
		return err
	}
	if ok {
		f.DrainedEvents = append(f.DrainedEvents, r.PullEvents()...)
	}
	return nil
}

// ListOpenByQuotation lists the quotation's pending and approved discount requests.
func (f *FakeRepository) ListOpenByQuotation(_ context.Context, tid tenant.ID, quotationID string) ([]approval.ID, error) {
	var out []approval.ID
	for _, id := range f.order {
		r := f.Store[id]
		if r.TenantID() == tid && r.Kind() == approval.KindDiscount && r.Subject().QuotationID == quotationID &&
			(r.State() == approval.StatePending || r.State() == approval.StateApproved) {
			out = append(out, id)
		}
	}
	return out, nil
}

// ExistsApprovedForRevision reports an approved request on the revision.
func (f *FakeRepository) ExistsApprovedForRevision(_ context.Context, tid tenant.ID, quotationID string, revision int64) (bool, error) {
	for _, r := range f.Store {
		if r.TenantID() == tid && r.Kind() == approval.KindDiscount && r.State() == approval.StateApproved &&
			r.Subject().QuotationID == quotationID && r.Subject().RevisionNumber == revision {
			return true, nil
		}
	}
	return false, nil
}

// GetLatestForRevision returns the newest request on the revision, or nil.
func (f *FakeRepository) GetLatestForRevision(_ context.Context, tid tenant.ID, quotationID string, revision int64) (*approval.Request, error) {
	for i := len(f.order) - 1; i >= 0; i-- {
		r := f.Store[f.order[i]]
		if r.TenantID() == tid && r.Kind() == approval.KindDiscount && r.Subject().QuotationID == quotationID && r.Subject().RevisionNumber == revision {
			return r, nil
		}
	}
	return nil, nil //nolint:nilnil // none is not an error
}

// ListByFilter applies the filter in its order (requests are added oldest first).
func (f *FakeRepository) ListByFilter(_ context.Context, tid tenant.ID, lf approval.ListFilter) ([]*approval.Request, error) {
	var out []*approval.Request
	for i := len(f.order) - 1; i >= 0; i-- {
		r := f.Store[f.order[i]]
		if r.TenantID() != tid || (lf.Kind != "" && r.Kind() != lf.Kind) {
			continue
		}
		if lf.Mine {
			if r.Requester() == lf.Caller {
				out = append(out, r)
			}
			continue
		}
		if r.State() != approval.StatePending || r.Requester() == lf.Caller || r.RequesterRank() <= lf.CallerRank {
			continue
		}
		if lf.Requesters != nil && !slices.Contains(lf.Requesters, membership.ID(r.Requester())) {
			continue
		}
		if lf.MaxValue != nil && r.RequestedValue() > *lf.MaxValue {
			continue
		}
		out = append(out, r)
	}
	if lf.OldestFirst || lf.Ascending {
		slices.Reverse(out)
	}
	if lf.CursorID != "" {
		out = slices.DeleteFunc(out, func(r *approval.Request) bool { return !pastCursor(r, lf) })
	}
	if lf.Limit > 0 && len(out) > lf.Limit {
		out = out[:lf.Limit]
	}
	return out, nil
}

// pastCursor reports whether r comes after the keyset cursor in the filter's order.
func pastCursor(r *approval.Request, lf approval.ListFilter) bool {
	c := cmp.Or(r.CreatedAt().Compare(lf.CursorCreatedAt), cmp.Compare(r.ID(), lf.CursorID))
	if lf.Ascending {
		return c > 0
	}
	return c < 0
}
