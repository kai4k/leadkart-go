// Package distributiontest is the in-memory fake of [distribution.Repository].
package distributiontest

import (
	"context"
	"slices"

	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository keeps a company's rules in memory.
type FakeRepository struct {
	rules map[tenant.ID]*distribution.Rules
}

// NewFakeRepository is an empty store.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{rules: map[tenant.ID]*distribution.Rules{}}
}

var _ distribution.Repository = (*FakeRepository)(nil)

// copyOf is what a store hands out: the caller's changes are not the store's until it saves them.
func copyOf(r *distribution.Rules) *distribution.Rules {
	items := r.Items()
	for i := range items {
		items[i].Members = slices.Clone(items[i].Members)
	}
	return distribution.UnmarshalFromDB(r.TenantID(), items, r.CapOpenLeads(), r.FallbackMembershipID(), r.FirstCallHours(), r.Version(), r.UpdatedAt(), r.UpdatedByMembershipID())
}

// Add stores a company's first rules.
func (f *FakeRepository) Add(_ context.Context, r *distribution.Rules) error {
	if _, ok := f.rules[r.TenantID()]; ok {
		return distribution.ErrExists
	}
	f.rules[r.TenantID()] = copyOf(r)
	return nil
}

// UpdateByID runs fn on a copy and stores it when fn answers true.
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenant.ID, fn func(*distribution.Rules) (bool, error)) error {
	cur, ok := f.rules[tenantID]
	if !ok {
		return distribution.ErrNotFound
	}
	work := copyOf(cur)
	save, err := fn(work)
	if err != nil {
		return err
	}
	if save {
		f.rules[tenantID] = work
	}
	return nil
}

// GetByTenant reads a copy.
func (f *FakeRepository) GetByTenant(_ context.Context, tenantID tenant.ID) (*distribution.Rules, error) {
	cur, ok := f.rules[tenantID]
	if !ok {
		return nil, distribution.ErrNotFound
	}
	return copyOf(cur), nil
}
