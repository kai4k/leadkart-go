// Package openingpayabletest provides the in-memory FakeRepository implementing
// [openingpayable.Repository] (TDL canon, ADR 0062).
package openingpayabletest

import (
	"context"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// FakeRepository is an in-memory [openingpayable.Repository]. Like the table's unique indexes, it
// refuses a second entry of one natural key ([openingpayable.ErrDuplicate]; an on-account entry without a
// number has none).
type FakeRepository struct {
	Store map[openingpayable.ID]*openingpayable.OpeningPayable
}

var _ openingpayable.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: map[openingpayable.ID]*openingpayable.OpeningPayable{}}
}

// AddMany satisfies [openingpayable.Repository]: all or nothing, like the one insert it stands for.
func (f *FakeRepository) AddMany(_ context.Context, tenantID tenancy.ID, ps []*openingpayable.OpeningPayable) error {
	seen := map[openingpayable.ID]bool{}
	keys := f.keys(tenantID)
	sourceKeys := map[string]bool{}
	for k := range f.sourceKeys(tenantID) {
		sourceKeys[k] = true
	}
	for _, p := range ps {
		if p.TenantID() != tenantID {
			return fmt.Errorf("openingpayabletest: entry %s belongs to another company", p.ID())
		}
		if _, dup := f.Store[p.ID()]; dup || seen[p.ID()] {
			return fmt.Errorf("openingpayabletest: entry %s already posted", p.ID())
		}
		if p.Key().Unique() && keys[p.Key()] {
			return fmt.Errorf("openingpayabletest: entry %s: %w", p.ID(), openingpayable.ErrDuplicate)
		}
		if o := p.Origin(); o != nil {
			if sourceKeys[o.SourceKey] {
				return fmt.Errorf("openingpayabletest: entry %s: %w", p.ID(), openingpayable.ErrSourceKeyTaken)
			}
			sourceKeys[o.SourceKey] = true
		}
		seen[p.ID()], keys[p.Key()] = true, true
	}
	for _, p := range ps {
		f.Store[p.ID()] = p
	}
	return nil
}

// keys is the set of natural keys tenantID's entries hold.
func (f *FakeRepository) keys(tenantID tenancy.ID) map[openingpayable.Key]bool {
	out := map[openingpayable.Key]bool{}
	for _, p := range f.Store {
		if p.TenantID() == tenantID && p.CancelledAt().IsZero() && p.Key().Unique() {
			out[p.Key()] = true
		}
	}
	return out
}

// GetByID satisfies [openingpayable.Repository].
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id openingpayable.ID) (*openingpayable.OpeningPayable, error) {
	p, ok := f.Store[id]
	if !ok || p.TenantID() != tenantID {
		return nil, openingpayable.ErrNotFound
	}
	return p, nil
}

// ListIDsByKey satisfies [openingpayable.Repository].
func (f *FakeRepository) ListIDsByKey(_ context.Context, tenantID tenancy.ID, keys []openingpayable.Key) (map[openingpayable.Key]openingpayable.ID, error) {
	asked := make(map[openingpayable.Key]bool, len(keys))
	for _, k := range keys {
		asked[k] = true
	}
	out := map[openingpayable.Key]openingpayable.ID{}
	for id, p := range f.Store {
		if p.TenantID() == tenantID && p.CancelledAt().IsZero() && p.Key().Unique() && asked[p.Key()] {
			out[p.Key()] = id
		}
	}
	return out, nil
}

// ListBillKeys satisfies [openingpayable.Repository].
func (f *FakeRepository) ListBillKeys(_ context.Context, tenantID tenancy.ID, supplierIDs []string) ([]openingpayable.Key, error) {
	var out []openingpayable.Key
	for _, p := range f.Store {
		if p.TenantID() == tenantID && p.CancelledAt().IsZero() && p.Kind() == openingpayable.KindBill && p.Number() != "" &&
			slices.Contains(supplierIDs, p.SupplierID()) {
			out = append(out, p.Key())
		}
	}
	return out, nil
}

// UpdateByID satisfies [openingpayable.Repository]. The mutator runs on a copy, stored only when it
// asks to persist, so a refusal leaves the stored entry as it was (a rollback).
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenancy.ID, id openingpayable.ID, mutator func(*openingpayable.OpeningPayable) (bool, error)) error {
	p, ok := f.Store[id]
	if !ok || p.TenantID() != tenantID {
		return openingpayable.ErrNotFound
	}
	cp := *p
	persist, err := mutator(&cp)
	if err != nil || !persist {
		return err
	}
	for other, o := range f.Store {
		if other != id && o.TenantID() == tenantID && o.CancelledAt().IsZero() && cp.Key().Unique() && o.Key() == cp.Key() {
			return fmt.Errorf("openingpayabletest: entry %s: %w", id, openingpayable.ErrDuplicate)
		}
	}
	f.Store[id] = &cp
	return nil
}

// sourceKeys is the set of source keys tenantID's entries carry.
func (f *FakeRepository) sourceKeys(tenantID tenancy.ID) map[string]openingpayable.Keyed {
	out := map[string]openingpayable.Keyed{}
	for id, p := range f.Store {
		if o := p.Origin(); o != nil && p.TenantID() == tenantID && p.CancelledAt().IsZero() {
			out[o.SourceKey] = openingpayable.Keyed{ID: id, ImportID: o.ImportID}
		}
	}
	return out
}

// ListIDsBySourceKeys satisfies [openingpayable.Repository].
func (f *FakeRepository) ListIDsBySourceKeys(_ context.Context, tenantID tenancy.ID, keys []string) (map[string]openingpayable.Keyed, error) {
	all := f.sourceKeys(tenantID)
	out := make(map[string]openingpayable.Keyed, len(keys))
	for _, k := range keys {
		if id, ok := all[k]; ok {
			out[k] = id
		}
	}
	return out, nil
}
