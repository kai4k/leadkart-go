// Package campaigntest holds an in-memory campaign.Repository for tests.
package campaigntest

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/campaign"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

var _ campaign.Repository = (*FakeRepository)(nil)

// FakeRepository keeps campaigns in memory.
type FakeRepository struct {
	ByID  map[campaign.ID]*campaign.Campaign
	Added []crmlead.ID
}

// NewFakeRepository is an empty in-memory campaign store.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{ByID: map[campaign.ID]*campaign.Campaign{}}
}

// Add satisfies the repository.
func (f *FakeRepository) Add(_ context.Context, c *campaign.Campaign) error {
	f.ByID[c.ID()] = c
	return nil
}

// UpdateByID satisfies the repository.
func (f *FakeRepository) UpdateByID(_ context.Context, _ tenancy.ID, id campaign.ID, fn func(*campaign.Campaign) (bool, error)) error {
	c := f.ByID[id]
	if c == nil {
		return campaign.ErrNotFound
	}
	next := *c
	changed, err := fn(&next)
	if err == nil && changed {
		*c = next
	}
	return err
}

// GetByID satisfies the repository.
func (f *FakeRepository) GetByID(_ context.Context, _ tenancy.ID, id campaign.ID) (*campaign.Campaign, error) {
	if c := f.ByID[id]; c != nil {
		return c, nil
	}
	return nil, campaign.ErrNotFound
}

// ListPage satisfies the repository.
func (f *FakeRepository) ListPage(context.Context, tenancy.ID, pagination.Cursor, int) (pagination.Page[*campaign.Campaign], error) {
	return pagination.Page[*campaign.Campaign]{}, nil
}

// AddMany satisfies the repository.
func (f *FakeRepository) AddMany(_ context.Context, _ tenancy.ID, _ campaign.ID, leadIDs []crmlead.ID, _ string, _ time.Time) (int, error) {
	f.Added = append(f.Added, leadIDs...)
	return len(leadIDs), nil
}
