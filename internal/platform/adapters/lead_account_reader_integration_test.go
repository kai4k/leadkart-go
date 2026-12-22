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
