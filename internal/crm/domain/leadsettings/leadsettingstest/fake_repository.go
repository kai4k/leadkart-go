// Package leadsettingstest holds an in-memory leadsettings.Repository for tests.
package leadsettingstest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
)

var _ leadsettings.Repository = (*FakeRepository)(nil)

// FakeRepository keeps lead settings in memory.
type FakeRepository struct {
	ByTenant map[tenancy.ID]*leadsettings.Settings
}

// NewFakeRepository is an empty in-memory lead-settings store.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{ByTenant: map[tenancy.ID]*leadsettings.Settings{}}
}

// Add satisfies the repository.
func (f *FakeRepository) Add(_ context.Context, s *leadsettings.Settings) error {
	if f.ByTenant[s.TenantID()] != nil {
		return leadsettings.ErrExists
	}
	f.ByTenant[s.TenantID()] = s
	return nil
}

// UpdateByID satisfies the repository.
func (f *FakeRepository) UpdateByID(_ context.Context, tid tenancy.ID, fn func(*leadsettings.Settings) error) error {
	s := f.ByTenant[tid]
	if s == nil {
		return leadsettings.ErrNotFound
	}
	return fn(s)
}

// GetByTenant satisfies the repository.
func (f *FakeRepository) GetByTenant(_ context.Context, tid tenancy.ID) (*leadsettings.Settings, error) {
	if s := f.ByTenant[tid]; s != nil {
		return s, nil
	}
	return nil, leadsettings.ErrNotFound
}

// GetTenantByWebFormKey satisfies the repository.
func (f *FakeRepository) GetTenantByWebFormKey(_ context.Context, key string) (tenancy.ID, error) {
	for tid, s := range f.ByTenant {
		if key != "" && s.WebFormKey() == key {
			return tid, nil
		}
	}
	return "", leadsettings.ErrNotFound
}
