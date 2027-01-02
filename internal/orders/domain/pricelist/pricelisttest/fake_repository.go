// Package pricelisttest is an in-memory [pricelist.Repository] for tests.
package pricelisttest

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
)

// FakeRepository keeps lists and their items in maps.
type FakeRepository struct {
	Rows  map[pricelist.ID]*pricelist.List
	items map[pricelist.ID]map[string]pricelist.Item
}

var _ pricelist.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Rows: map[pricelist.ID]*pricelist.List{}, items: map[pricelist.ID]map[string]pricelist.Item{}}
}

// Add stores the list and its items.
func (f *FakeRepository) Add(_ context.Context, l *pricelist.List, items []pricelist.Item) error {
	f.Rows[l.ID()] = l
	f.write(l.ID(), items)
	return nil
}

// GetByID returns the company's list.
func (f *FakeRepository) GetByID(_ context.Context, tid tenancy.ID, id pricelist.ID) (*pricelist.List, error) {
	if l, ok := f.Rows[id]; ok && l.TenantID() == tid {
		return l, nil
	}
	return nil, pricelist.ErrNotFound
}

// ListItems returns the products still on the list, by SKU.
func (f *FakeRepository) ListItems(ctx context.Context, tid tenancy.ID, id pricelist.ID) ([]pricelist.Item, error) {
	if _, err := f.GetByID(ctx, tid, id); err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(slices.Collect(maps.Values(f.items[id])), func(i pricelist.Item) bool { return i.RatePaise == 0 })
	slices.SortFunc(out, func(a, b pricelist.Item) int { return strings.Compare(a.SKU, b.SKU) })
	return out, nil
}

// UpdateByID runs the mutator and writes the items.
func (f *FakeRepository) UpdateByID(ctx context.Context, tid tenancy.ID, id pricelist.ID, items []pricelist.Item,
	mutator func(*pricelist.List) error,
) error {
	l, err := f.GetByID(ctx, tid, id)
	if err != nil {
		return err
	}
	if err := mutator(l); err != nil {
		return err
	}
	f.write(id, items)
	return nil
}

func (f *FakeRepository) write(id pricelist.ID, items []pricelist.Item) {
	if f.items[id] == nil {
		f.items[id] = map[string]pricelist.Item{}
	}
	for _, it := range items {
		f.items[id][it.ProductID] = it
	}
}
