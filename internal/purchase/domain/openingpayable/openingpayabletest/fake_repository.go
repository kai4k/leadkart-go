// Package openingpayabletest provides the in-memory FakeRepository implementing
// [openingpayable.Repository] (TDL canon, ADR 0062).
package openingpayabletest

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// FakeRepository is an in-memory [openingpayable.Repository].
type FakeRepository struct {
	Store map[openingpayable.ID]*openingpayable.OpeningPayable
}

var _ openingpayable.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: map[openingpayable.ID]*openingpayable.OpeningPayable{}}
}

// AddMany satisfies [openingpayable.Repository]: all or nothing, like the one insert it stands for.
func (f *FakeRepository) AddMany(_ context.Context, tenantID tenant.ID, ps []*openingpayable.OpeningPayable) error {
	seen := map[openingpayable.ID]bool{}
	for _, p := range ps {
		if p.TenantID() != tenantID {
			return fmt.Errorf("openingpayabletest: entry %s belongs to another company", p.ID())
		}
		if _, dup := f.Store[p.ID()]; dup || seen[p.ID()] {
			return fmt.Errorf("openingpayabletest: entry %s already posted", p.ID())
		}
		seen[p.ID()] = true
	}
	for _, p := range ps {
		f.Store[p.ID()] = p
	}
	return nil
}

// GetByID satisfies [openingpayable.Repository].
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id openingpayable.ID) (*openingpayable.OpeningPayable, error) {
	p, ok := f.Store[id]
	if !ok || p.TenantID() != tenantID {
		return nil, openingpayable.ErrNotFound
	}
	return p, nil
}

// UpdateByID satisfies [openingpayable.Repository]. The mutator runs on a copy, stored only when it
// asks to persist, so a refusal leaves the stored entry as it was (a rollback).
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenant.ID, id openingpayable.ID, mutator func(*openingpayable.OpeningPayable) (bool, error)) error {
	p, ok := f.Store[id]
	if !ok || p.TenantID() != tenantID {
		return openingpayable.ErrNotFound
	}
	cp := *p
	persist, err := mutator(&cp)
	if err != nil || !persist {
		return err
	}
	f.Store[id] = &cp
	return nil
}
