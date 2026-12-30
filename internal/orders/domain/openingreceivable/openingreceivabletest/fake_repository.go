// Package openingreceivabletest provides the in-memory FakeRepository implementing
// [openingreceivable.Repository] (TDL canon, ADR 0062).
package openingreceivabletest

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// FakeRepository is an in-memory [openingreceivable.Repository]. Like the table's unique indexes, it
// refuses a second entry of one natural key ([openingreceivable.ErrDuplicate]; an on-account entry without a
// number has none).
type FakeRepository struct {
	Store  map[openingreceivable.ID]*openingreceivable.OpeningReceivable
	Moved  map[openingreceivable.ID]int64
	events []openingreceivable.Registered
}

var _ openingreceivable.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: map[openingreceivable.ID]*openingreceivable.OpeningReceivable{}}
}

// AddMany satisfies [openingreceivable.Repository]: all or nothing, like the one insert it stands for.
func (f *FakeRepository) AddMany(_ context.Context, tenantID tenancy.ID, rs []*openingreceivable.OpeningReceivable) error {
	seen := map[openingreceivable.ID]bool{}
	keys := f.keys(tenantID)
	sources := f.sourceKeys(tenantID)
	for _, r := range rs {
		if r.TenantID() != tenantID {
			return fmt.Errorf("openingreceivabletest: entry %s belongs to another company", r.ID())
		}
		if _, dup := f.Store[r.ID()]; dup || seen[r.ID()] {
			return fmt.Errorf("openingreceivabletest: entry %s already posted", r.ID())
		}
		if r.Key().Unique() && keys[r.Key()] {
			return fmt.Errorf("openingreceivabletest: entry %s: %w", r.ID(), openingreceivable.ErrDuplicate)
		}
		if k := r.Origin().SourceKey; k != "" {
			if sources[k] {
				return fmt.Errorf("openingreceivabletest: entry %s: %w", r.ID(), openingreceivable.ErrSourceKeyTaken)
			}
			sources[k] = true
		}
		seen[r.ID()], keys[r.Key()] = true, true
	}
	for _, r := range rs {
		f.Store[r.ID()] = r
		f.events = append(f.events, r.PullEvents()...)
	}
	return nil
}

// keys is the set of natural keys tenantID's entries hold.
func (f *FakeRepository) keys(tenantID tenancy.ID) map[openingreceivable.Key]bool {
	out := map[openingreceivable.Key]bool{}
	for _, r := range f.Store {
		if r.TenantID() == tenantID && r.Key().Unique() && r.CancelledAt().IsZero() {
			out[r.Key()] = true
		}
	}
	return out
}

// GetByID satisfies [openingreceivable.Repository].
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id openingreceivable.ID) (*openingreceivable.OpeningReceivable, error) {
	r, ok := f.Store[id]
	if !ok || r.TenantID() != tenantID {
		return nil, openingreceivable.ErrNotFound
	}
	return r, nil
}

// ListIDsByKey satisfies [openingreceivable.Repository].
func (f *FakeRepository) ListIDsByKey(_ context.Context, tenantID tenancy.ID, keys []openingreceivable.Key) (map[openingreceivable.Key]openingreceivable.ID, error) {
	asked := make(map[openingreceivable.Key]bool, len(keys))
	for _, k := range keys {
		asked[k] = true
	}
	out := map[openingreceivable.Key]openingreceivable.ID{}
	for id, r := range f.Store {
		if r.TenantID() == tenantID && r.Key().Unique() && asked[r.Key()] && r.CancelledAt().IsZero() {
			out[r.Key()] = id
		}
	}
	return out, nil
}

// sourceKeys is the set of source keys tenantID's entries hold.
func (f *FakeRepository) sourceKeys(tenantID tenancy.ID) map[string]bool {
	out := map[string]bool{}
	for _, r := range f.Store {
		if r.TenantID() == tenantID && r.Origin().SourceKey != "" && r.CancelledAt().IsZero() {
			out[r.Origin().SourceKey] = true
		}
	}
	return out
}

// ListIDsBySourceKeys satisfies [openingreceivable.Repository].
func (f *FakeRepository) ListIDsBySourceKeys(_ context.Context, tenantID tenancy.ID, keys []string) (map[string]bulkimport.Known, error) {
	asked := make(map[string]bool, len(keys))
	for _, k := range keys {
		asked[k] = true
	}
	out := map[string]bulkimport.Known{}
	for id, r := range f.Store {
		if k := r.Origin().SourceKey; r.TenantID() == tenantID && asked[k] && r.CancelledAt().IsZero() {
			out[k] = bulkimport.Known{RecordID: id.String(), ImportID: r.Origin().ImportID}
		}
	}
	return out, nil
}

// Registered is the Registered facts of every entry stored, in order.
func (f *FakeRepository) Registered() []openingreceivable.Registered {
	return append([]openingreceivable.Registered(nil), f.events...)
}

// GetMovedPaise satisfies [openingreceivable.Repository] from Moved, which a test sets.
func (f *FakeRepository) GetMovedPaise(_ context.Context, _ tenancy.ID, id openingreceivable.ID) (int64, error) {
	return f.Moved[id], nil
}

// UpdateByID satisfies [openingreceivable.Repository]. The mutator runs on a copy, stored only when it asks
// to persist, so a refusal leaves the stored entry as it was (a rollback); like the unique indexes, a key
// another entry holds is [openingreceivable.ErrDuplicate].
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenancy.ID, id openingreceivable.ID, mutator func(*openingreceivable.OpeningReceivable) (bool, error)) error {
	r, ok := f.Store[id]
	if !ok || r.TenantID() != tenantID {
		return openingreceivable.ErrNotFound
	}
	cp := *r
	persist, err := mutator(&cp)
	if err != nil || !persist {
		return err
	}
	for other, o := range f.Store {
		if other != id && o.TenantID() == tenantID && cp.Key().Unique() && o.Key() == cp.Key() && o.CancelledAt().IsZero() {
			return fmt.Errorf("openingreceivabletest: entry %s: %w", id, openingreceivable.ErrDuplicate)
		}
	}
	f.Store[id] = &cp
	return nil
}
