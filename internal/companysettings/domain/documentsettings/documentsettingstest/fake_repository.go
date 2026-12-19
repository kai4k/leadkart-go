// Package documentsettingstest holds the in-memory fake of documentsettings.Repository.
package documentsettingstest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository keeps settings in memory. Not safe for concurrent use.
type FakeRepository struct {
	stored map[tenant.ID]documentsettings.Snapshot
}

// NewFakeRepository answers an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{stored: map[tenant.ID]documentsettings.Snapshot{}}
}

var _ documentsettings.Repository = (*FakeRepository)(nil)

// GetByID satisfies [documentsettings.Repository].
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID) (*documentsettings.Settings, error) {
	if s, ok := r.stored[tenantID]; ok {
		return documentsettings.UnmarshalFromDB(s), nil
	}
	return documentsettings.New(tenantID)
}

// UpdateByID satisfies [documentsettings.Repository].
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, mutator func(*documentsettings.Settings) (bool, error)) error {
	s, err := r.GetByID(ctx, tenantID)
	if err != nil {
		return err
	}
	persist, err := mutator(s)
	if err != nil || !persist {
		return err
	}
	r.stored[tenantID] = documentsettings.Snapshot{
		TenantID: tenantID, Fields: s.Fields(), Version: s.Version(), UpdatedAt: s.UpdatedAt(), UpdatedBy: s.UpdatedBy(),
	}
	return nil
}
