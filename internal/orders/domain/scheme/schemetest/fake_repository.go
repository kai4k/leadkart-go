// Package schemetest provides an in-memory [scheme.Repository] for handler tests.
package schemetest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme"
)

// FakeRepository stores schemes in memory.
type FakeRepository struct {
	Rows map[scheme.ID]*scheme.Scheme
}

var _ scheme.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns a repository holding the given schemes.
func NewFakeRepository(seed ...*scheme.Scheme) *FakeRepository {
	f := &FakeRepository{Rows: map[scheme.ID]*scheme.Scheme{}}
	for _, s := range seed {
		f.Rows[s.ID()] = s
	}
	return f
}

// Add stores s.
func (f *FakeRepository) Add(_ context.Context, s *scheme.Scheme) error {
	f.Rows[s.ID()] = s
	return nil
}

// GetByID returns the company's scheme.
func (f *FakeRepository) GetByID(_ context.Context, tid tenancy.ID, id scheme.ID) (*scheme.Scheme, error) {
	if s, ok := f.Rows[id]; ok && s.TenantID() == tid {
		return s, nil
	}
	return nil, scheme.ErrNotFound
}

// ListByIDs returns the company's schemes found.
func (f *FakeRepository) ListByIDs(ctx context.Context, tid tenancy.ID, ids []scheme.ID) (map[scheme.ID]*scheme.Scheme, error) {
	out := map[scheme.ID]*scheme.Scheme{}
	for _, id := range ids {
		if s, err := f.GetByID(ctx, tid, id); err == nil {
			out[id] = s
		}
	}
	return out, nil
}

// UpdateByID runs mutator on the stored scheme.
func (f *FakeRepository) UpdateByID(ctx context.Context, tid tenancy.ID, id scheme.ID, mutator func(*scheme.Scheme) (bool, error)) error {
	s, err := f.GetByID(ctx, tid, id)
	if err != nil {
		return err
	}
	edited := *s
	ok, err := mutator(&edited)
	if err != nil || !ok {
		return err
	}
	f.Rows[id] = &edited
	return nil
}
