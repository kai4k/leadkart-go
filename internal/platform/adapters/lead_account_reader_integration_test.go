//go:build integration

// arch-test:no-synctest — a real Postgres read; no clock to advance.
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-parallel — the account rows are platform-wide and the list counts them.

package adapters_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// 9999-12-31 is a date a company can end on: it must not vanish from the staff's list, which binds an open end as the
// last date.
func TestLeadAccountReader_ACompanyEndingOnTheLastDateIsListed(t *testing.T) {
	t.Parallel()
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	now := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	accounts := adapters.NewLeadAccountRepository(pool, tx)
	tenant := leadaccount.TenantID(ids.NewV7().String())
	a, err := leadaccount.NewForTenant(tenant, "Forever Pharma", "forever-"+tenant.String()[:8], now)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.Add(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	last := time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, nil, &last, nil, leadaccount.BusinessDay(now))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpdateByID(t.Context(), tenant, func(a *leadaccount.LeadAccount) (bool, error) {
		return true, a.ChangeEntitlement(e, ids.NewV7().String(), "pilot", now)
	}); err != nil {
		t.Fatal(err)
	}

	reader := adapters.NewLeadAccountReader(pool, tx)
	for _, key := range []string{query.SortCompanyName, query.SortEndsOn, query.SortAllowanceUsed} {
		rows, err := reader.ListEntitlements(t.Context(), listquery.Sort{Key: key, Dir: listquery.Asc}, query.EntitlementFilter{}, pagination.Cursor{}, leadaccount.BusinessDay(now), 100)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		var found bool
		for _, r := range rows {
			found = found || r.TenantID == tenant.String()
		}
		if !found {
			t.Errorf("sorted by %s the list (%d rows) lacks the company that ends on 9999-12-31", key, len(rows))
		}
	}
}

// Each offered sort pages one company at a time and lists every company once, across the end-date null segment.
func TestLeadAccountReader_PagesEverySortWithNoRowTwice(t *testing.T) {
	t.Parallel()
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	now := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	accounts := adapters.NewLeadAccountRepository(pool, tx)
	ends := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	var tenants []string
	for _, endsOn := range []*time.Time{&ends, nil, nil} {
		tenant := leadaccount.TenantID(ids.NewV7().String())
		a, err := leadaccount.NewForTenant(tenant, "Paged Pharma", "paged-"+tenant.String(), now)
		if err != nil {
			t.Fatal(err)
		}
		if err := accounts.Add(t.Context(), a); err != nil {
			t.Fatal(err)
		}
		e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, nil, endsOn, nil, leadaccount.BusinessDay(now))
		if err != nil {
			t.Fatal(err)
		}
		if err := accounts.UpdateByID(t.Context(), tenant, func(a *leadaccount.LeadAccount) (bool, error) {
			return true, a.ChangeEntitlement(e, ids.NewV7().String(), "pilot", now)
		}); err != nil {
			t.Fatal(err)
		}
		tenants = append(tenants, tenant.String())
	}

	kinds := map[string]pagination.ValueKind{
		query.SortCompanyName: pagination.ValueText, query.SortEndsOn: pagination.ValueTime.Nullable(), query.SortAllowanceUsed: pagination.ValueNum,
	}
	h := query.NewListEntitlementsHandler(adapters.NewLeadAccountReader(pool, tx), func() time.Time { return now })
	for _, key := range []string{query.SortCompanyName, query.SortEndsOn, query.SortAllowanceUsed} {
		for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
			q := query.ListEntitlementsQuery{Sort: listquery.Sort{Key: key, Dir: dir}, PageSize: 1}
			seen := map[string]bool{}
			for {
				page, err := h.Handle(t.Context(), q)
				if err != nil {
					t.Fatalf("%s: %v", q.Sort, err)
				}
				for _, v := range page.Items {
					if seen[v.TenantID] {
						t.Fatalf("%s: company %s listed twice", q.Sort, v.TenantID)
					}
					seen[v.TenantID] = true
				}
				if !page.HasMore {
					break
				}
				if q.Cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindPlatform(pagination.ListPlatformEntitlements), q.Sort.String(), kinds[key]); err != nil {
					t.Fatalf("%s: decode the cursor: %v", q.Sort, err)
				}
			}
			for _, id := range tenants {
				if !seen[id] {
					t.Errorf("%s: company %s never listed", q.Sort, id)
				}
			}
		}
	}
}
