// Package openingreceivabletest provides the in-memory FakeRepository implementing
// [openingreceivable.Repository] (TDL canon, ADR 0062).
package openingreceivabletest

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// FakeRepository is an in-memory [openingreceivable.Repository].
type FakeRepository struct {
	Store map[openingreceivable.ID]*openingreceivable.OpeningReceivable
}

var _ openingreceivable.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: map[openingreceivable.ID]*openingreceivable.OpeningReceivable{}}
}

// AddMany satisfies [openingreceivable.Repository]: all or nothing, like the one insert it stands for.
func (f *FakeRepository) AddMany(_ context.Context, tenantID tenant.ID, rs []*openingreceivable.OpeningReceivable) error {
	seen := map[openingreceivable.ID]bool{}
	for _, r := range rs {
		if r.TenantID() != tenantID {
			return fmt.Errorf("openingreceivabletest: entry %s belongs to another company", r.ID())
		}
		if _, dup := f.Store[r.ID()]; dup || seen[r.ID()] {
			return fmt.Errorf("openingreceivabletest: entry %s already posted", r.ID())
		}
		seen[r.ID()] = true
	}
	for _, r := range rs {
		f.Store[r.ID()] = r
	}
	return nil
}

// GetByID satisfies [openingreceivable.Repository].
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id openingreceivable.ID) (*openingreceivable.OpeningReceivable, error) {
	r, ok := f.Store[id]
	if !ok || r.TenantID() != tenantID {
		return nil, openingreceivable.ErrNotFound
	}
	return r, nil
}
