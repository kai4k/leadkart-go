// Package renditiontest is the in-memory rendition repository of unit tests.
package renditiontest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository holds renditions in memory; it is not safe for concurrent use.
type FakeRepository struct {
	ByKey map[rendition.Key]*rendition.Rendition
}

var _ rendition.Repository = (*FakeRepository)(nil)

// NewFakeRepository answers an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{ByKey: map[rendition.Key]*rendition.Rendition{}}
}

// Add stores r unless its key is taken.
func (f *FakeRepository) Add(_ context.Context, r *rendition.Rendition) error {
	if _, ok := f.ByKey[r.Key()]; ok {
		return rendition.ErrKeyTaken
	}
	f.ByKey[r.Key()] = r
	return nil
}

// GetByKey answers the company's rendition of key.
func (f *FakeRepository) GetByKey(_ context.Context, tenantID tenant.ID, key rendition.Key) (*rendition.Rendition, error) {
	if r, ok := f.ByKey[key]; ok && r.TenantID() == tenantID {
		return r, nil
	}
	return nil, rendition.ErrNotFound
}

// GetByID answers the company's rendition of id.
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id rendition.ID) (*rendition.Rendition, error) {
	for _, r := range f.ByKey {
		if r.ID() == id && r.TenantID() == tenantID {
			return r, nil
		}
	}
	return nil, rendition.ErrNotFound
}
