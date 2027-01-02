//go:build integration

package adapters_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
)

// arch-test:no-timeout-needed — per-test clone database; a handful of short tenant-scoped txs.
//
// SQL-contract: the overlap exclusion constraint, the item upsert and the party-before-tier order of rates in force.
func TestPriceListRepository_StoresItemsRefusesOverlapAndGivesRatesInForce(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	repo := adapters.NewPriceListRepository(pool, pg.NewTransactor(pool))
	ctx := t.Context()
	tid := tenancy.ID(uuid.NewString())
	by := memberid.ID(uuid.NewString())
	lead, product, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	day := func(d int) time.Time { return time.Date(2026, 7, d, 0, 0, 0, 0, time.UTC) }

	add := func(tier, leadID string, from, to int, rates ...pricelist.Item) *pricelist.List {
		t.Helper()
		terms := pricelist.Terms{Name: tier, Tier: tier, LeadID: leadID, ValidFrom: day(from)}
		if to > 0 {
			terms.ValidTo = day(to)
		}
		l, err := pricelist.New(pricelist.ID(uuid.NewString()), tid, terms, by, nowUTC())
		if err != nil {
			t.Fatalf("new: %v", err)
		}
		if err := repo.Add(ctx, l, rates); err != nil {
			t.Fatalf("add: %v", err)
		}
		return l
	}
	activate := func(l *pricelist.List) error {
		return repo.UpdateByID(ctx, tid, l.ID(), nil, func(cur *pricelist.List) error {
			return cur.Activate(cur.Version(), by, nowUTC())
		})
	}
	item := func(id string, paise int64) pricelist.Item {
		return pricelist.Item{ProductID: id, SKU: "S-" + id[:4], ProductName: "P", RatePaise: paise}
	}

	ptr := add(pricelist.TierPTR, "", 1, 10, item(product, 900), item(other, 500))
	party := add(pricelist.TierParty, lead, 1, 0, item(product, 700))
	clash := add(pricelist.TierPTR, "", 10, 0)
	next := add(pricelist.TierPTR, "", 11, 0, item(product, 950))
	for _, l := range []*pricelist.List{ptr, party, next} {
		if err := activate(l); err != nil {
			t.Fatalf("activate %s: %v", l.Terms().Name, err)
		}
	}
	if err := activate(clash); !errors.Is(err, pricelist.ErrOverlap) {
		t.Fatalf("overlap: got %v, want ErrOverlap", err)
	}

	// Taking a product off keeps the row and hides it.
	if err := repo.UpdateByID(ctx, tid, clash.ID(), []pricelist.Item{item(product, 1)}, func(*pricelist.List) error { return nil }); err != nil {
		t.Fatalf("set items: %v", err)
	}
	if err := repo.UpdateByID(ctx, tid, clash.ID(), []pricelist.Item{item(product, 0)}, func(*pricelist.List) error { return nil }); err != nil {
		t.Fatalf("remove item: %v", err)
	}
	if items, err := repo.ListItems(ctx, tid, clash.ID()); err != nil || len(items) != 0 {
		t.Fatalf("items after removal: %v %v", items, err)
	}

	rates, err := repo.RatesInForce(ctx, tid, lead, []string{product, other}, day(10))
	if err != nil {
		t.Fatalf("rates: %v", err)
	}
	if rates.Tier != pricelist.TierPTR || rates.Rates[product].RatePaise != 700 || rates.Rates[product].ListID != party.ID() ||
		rates.Rates[other].RatePaise != 500 {
		t.Fatalf("day 10: %+v", rates)
	}
	rates, err = repo.RatesInForce(ctx, tid, uuid.NewString(), []string{product, other}, day(11))
	if err != nil {
		t.Fatalf("rates: %v", err)
	}
	if rates.Rates[product].RatePaise != 950 || len(rates.Rates) != 1 {
		t.Fatalf("day 11, no party list: %+v", rates)
	}
}
