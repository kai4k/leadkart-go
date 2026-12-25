//go:build integration

// SQL-contract: the staff catalogue's filters, sorts and buyers, and the tier and discount-rule writes.
// arch-test:no-synctest — a real Postgres read; no clock to advance.
// arch-test:no-timeout-needed — every call uses t.Context().

package adapters_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// SQL-contract: catalogue filters, sorts, buyers and the missing row
func TestCatalogueReader_FiltersSortsAndBuyers(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	reader := adapters.NewCatalogueReader(f.pool, f.tx)
	open, _ := f.seed(seedSpec{})
	exclusive := platformleadtest.Publish()
	exclusive.SaleLimit = 1
	sold, _ := f.seed(seedSpec{pub: exclusive})
	unlisted, _ := f.seed(seedSpec{})
	buyer := newTenant()
	f.buy(sold, buyer)
	if err := f.leads.UpdateByID(t.Context(), unlisted, func(l *platformlead.PlatformLead) (bool, error) {
		return true, l.Unlist("duplicate", nowUTC())
	}); err != nil {
		t.Fatal(err)
	}

	ids := func(sort listquery.Sort, flt query.CatalogueFilter) []string {
		t.Helper()
		rows, err := reader.ListCatalogue(t.Context(), sort, flt, pagination.Cursor{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	no := false
	newest := listquery.Sort{Key: "last_verified_at", Dir: listquery.Desc}
	for name, tc := range map[string]struct {
		sort listquery.Sort
		flt  query.CatalogueFilter
		want []platformlead.ID
	}{
		"everything, newest":  {newest, query.CatalogueFilter{}, []platformlead.ID{open, sold, unlisted}},
		"unlisted":            {newest, query.CatalogueFilter{ListingStates: []string{"unlisted"}}, []platformlead.ID{unlisted}},
		"listed":              {newest, query.CatalogueFilter{ListingStates: []string{"listed"}}, []platformlead.ID{open, sold}},
		"sold out":            {newest, query.CatalogueFilter{Open: &no}, []platformlead.ID{sold}},
		"most bought first":   {listquery.Sort{Key: "purchase_count", Dir: listquery.Desc}, query.CatalogueFilter{ListingStates: []string{"listed"}}, []platformlead.ID{sold, open}},
		"fewest slots, first": {listquery.Sort{Key: "slots", Dir: listquery.Asc}, query.CatalogueFilter{ListingStates: []string{"listed"}}, []platformlead.ID{sold, open}},
	} {
		want := []string{}
		for _, id := range tc.want {
			want = append(want, id.String())
		}
		if got := ids(tc.sort, tc.flt); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}

	d, err := reader.GetCatalogueLead(t.Context(), sold)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Buyers) != 1 || d.Buyers[0].TenantID != buyer.String() || d.PurchaseCount != 1 || d.MobileE164 == "" {
		t.Errorf("detail = %+v, want the one buyer and the contact's own facts", d)
	}
	if _, err := reader.GetCatalogueLead(t.Context(), platformlead.ID(uuid.NewString())); !errors.Is(err, platformlead.ErrNotFound) {
		t.Errorf("unknown lead: %v, want ErrNotFound", err)
	}
}

// SQL-contract: tier and discount-rule upserts, stamped
func TestCatalogueReader_TierAndDiscountRuleWrites(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	reader := adapters.NewCatalogueReader(f.pool, f.tx)
	ctx := t.Context()
	by := unverifiedcontact.MembershipID(uuid.NewString())

	seeded, err := reader.ListTiers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range seeded {
		if want := map[string]int64{"standard": 5000, "priority": 7500, "premium": 10000}[v.Code]; v.BasePricePaisa != want {
			t.Errorf("seeded %s price = %d, want %d", v.Code, v.BasePricePaisa, want)
		}
	}

	if err := reader.SetTier(ctx, platformlead.TierStandard, 5, 45000, by, nowUTC()); err != nil {
		t.Fatal(err)
	}
	tiers, err := reader.ListTiers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(tiers, func(v query.TierView) bool { return v.Code == "standard" })
	if i < 0 || tiers[i].DefaultSaleLimit != 5 || tiers[i].BasePricePaisa != 45000 || tiers[i].UpdatedBy != by.String() {
		t.Errorf("tiers = %+v, want standard stored and stamped", tiers)
	}
	if err := reader.SetTier(ctx, platformlead.Tier("gold"), 5, 1, by, nowUTC()); !errors.Is(err, adapters.ErrTierNotFound) {
		t.Errorf("unknown tier: %v, want ErrTierNotFound", err)
	}

	if err := reader.SetDiscountRule(ctx, platformlead.VolumeDiscount{PerShareBps: 1000, CapBps: 4000}, by, nowUTC()); err != nil {
		t.Fatal(err)
	}
	rule, err := reader.DiscountRule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rule.PerShareBps != 1000 || rule.CapBps != 4000 || rule.UpdatedBy != by.String() {
		t.Errorf("rule = %+v, want 1000/4000 stamped", rule)
	}
}
