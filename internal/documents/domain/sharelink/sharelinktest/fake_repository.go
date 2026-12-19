// Package sharelinktest holds the in-memory share link repository.
package sharelinktest

import (
	"cmp"
	"context"
	"crypto/sha256"
	"slices"

	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository is a [sharelink.Repository] over a map.
type FakeRepository struct {
	links map[sharelink.ID]sharelink.ShareLink
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{links: map[sharelink.ID]sharelink.ShareLink{}}
}

var _ sharelink.Repository = (*FakeRepository)(nil)

// Add stores a copy of l.
func (f *FakeRepository) Add(_ context.Context, l *sharelink.ShareLink) error {
	f.links[l.ID()] = *l
	return nil
}

// GetByID answers a copy of the company's link.
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id sharelink.ID) (*sharelink.ShareLink, error) {
	l, ok := f.links[id]
	if !ok || l.TenantID() != tenantID {
		return nil, sharelink.ErrNotFound
	}
	return &l, nil
}

// GetByTokenHash answers a copy of the link with the hash.
func (f *FakeRepository) GetByTokenHash(_ context.Context, hash [sha256.Size]byte) (*sharelink.ShareLink, error) {
	for _, l := range f.links {
		if l.TokenHash() == hash {
			return &l, nil
		}
	}
	return nil, sharelink.ErrNotFound
}

// ListBySource answers the document's links, newest first.
func (f *FakeRepository) ListBySource(_ context.Context, tenantID tenant.ID, k kind.Slug, sourceID string, limit int) ([]*sharelink.ShareLink, error) {
	var out []*sharelink.ShareLink
	for _, l := range f.links {
		if l.TenantID() == tenantID && l.Kind() == k && l.SourceID() == sourceID {
			out = append(out, &l)
		}
	}
	slices.SortFunc(out, func(a, b *sharelink.ShareLink) int {
		return cmp.Or(b.CreatedAt().Compare(a.CreatedAt()), cmp.Compare(b.ID(), a.ID()))
	})
	return out[:min(len(out), max(limit, 0))], nil
}

// UpdateByID applies fn to the company's link and keeps the result when fn answers true.
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenant.ID, id sharelink.ID, fn func(*sharelink.ShareLink) (bool, error)) error {
	l, ok := f.links[id]
	if !ok || l.TenantID() != tenantID {
		return sharelink.ErrNotFound
	}
	save, err := fn(&l)
	if err != nil {
		return err
	}
	if save {
		f.links[id] = l
	}
	return nil
}
