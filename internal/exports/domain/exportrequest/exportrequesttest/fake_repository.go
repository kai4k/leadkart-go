// Package exportrequesttest holds the in-memory export request repository.
package exportrequesttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

// FakeRepository is an [exportrequest.Repository] over a map.
type FakeRepository struct {
	requests map[exportrequest.ID]exportrequest.ExportRequest
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{requests: map[exportrequest.ID]exportrequest.ExportRequest{}}
}

var _ exportrequest.Repository = (*FakeRepository)(nil)

// Add stores a copy of r, or answers the identical pending one.
func (f *FakeRepository) Add(_ context.Context, r *exportrequest.ExportRequest) (exportrequest.ID, error) {
	var pending []*exportrequest.ExportRequest
	for _, p := range f.requests {
		if p.TenantID() == r.TenantID() && p.MembershipID() == r.MembershipID() && p.Status() == exportrequest.StatusPending {
			pending = append(pending, &p)
		}
	}
	existing, err := exportrequest.Admit(pending, r)
	if err != nil || existing != "" {
		return existing, err
	}
	r.PullEvents()
	f.requests[r.ID()] = *r
	return r.ID(), nil
}

// GetByID answers a copy of the company's request.
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id exportrequest.ID) (*exportrequest.ExportRequest, error) {
	r, ok := f.requests[id]
	if !ok || r.TenantID() != tenantID {
		return nil, exportrequest.ErrNotFound
	}
	return &r, nil
}

// UpdateByID stores what fn leaves.
func (f *FakeRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id exportrequest.ID, fn func(*exportrequest.ExportRequest) error) error {
	r, err := f.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if err := fn(r); err != nil {
		return err
	}
	r.PullEvents()
	f.requests[id] = *r
	return nil
}
