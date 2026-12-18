package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
)

type fakeEntitlementReader struct{ rows []query.EntitlementView }

func (f fakeEntitlementReader) ListEntitlements(_ context.Context, _ listquery.Sort, _ query.EntitlementFilter, _ pagination.Cursor, _ time.Time, limit int) ([]query.EntitlementView, error) {
	return f.rows[:min(limit, len(f.rows))], nil
}

func entitlementNow() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }

// The cursor of a page's last row is issued for the sort asked, standing on the value that sort orders by.
func TestListEntitlements_CursorIsForTheSortAsked(t *testing.T) {
	t.Parallel()
	ends := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	rows := []query.EntitlementView{
		{TenantID: ids.NewV7().String(), NameKey: "acme", AllowanceUsed: 3, EndsOn: &ends},
		{TenantID: ids.NewV7().String(), NameKey: "beta", AllowanceUsed: 2},
		{TenantID: ids.NewV7().String(), NameKey: "cora", AllowanceUsed: 1},
	}
	h := query.NewListEntitlementsHandler(fakeEntitlementReader{rows: rows}, entitlementNow)
	for _, tc := range []struct {
		sort  listquery.Sort
		check func(c pagination.Cursor) bool
	}{
		{listquery.Sort{Key: "allowance_used", Dir: listquery.Desc}, func(c pagination.Cursor) bool { return c.Num != nil && *c.Num == 2 }},
		{listquery.Sort{Key: "company_name", Dir: listquery.Asc}, func(c pagination.Cursor) bool { return c.Text != nil && *c.Text == "beta" }},
		{listquery.Sort{Key: "ends_on", Dir: listquery.Asc}, func(c pagination.Cursor) bool { return c.Null && c.SortValue.IsZero() }},
	} {
		page, err := h.Handle(t.Context(), query.ListEntitlementsQuery{Sort: tc.sort, PageSize: 2})
		if err != nil || !page.HasMore || len(page.Items) != 2 {
			t.Fatalf("%s: page = %+v, %v", tc.sort, page, err)
		}
		kind := map[string]pagination.ValueKind{"allowance_used": pagination.ValueNum, "company_name": pagination.ValueText, "ends_on": pagination.ValueTime.Nullable()}[tc.sort.Key]
		c, err := pagination.DecodeFor(page.NextCursor, pagination.BindPlatform(pagination.ListPlatformEntitlements), tc.sort.String(), kind)
		if err != nil || !tc.check(c) || c.ID != rows[1].TenantID {
			t.Errorf("%s: cursor = %+v, %v", tc.sort, c, err)
		}
	}
}

func TestGetEntitlement_UnknownCompanyIsNotFound(t *testing.T) {
	t.Parallel()
	h := query.NewGetEntitlementHandler(leadaccounttest.NewFakeRepository(), entitlementNow)
	if _, err := h.Handle(t.Context(), query.GetEntitlementQuery{TenantID: leadaccount.TenantID(ids.NewV7().String())}); err == nil {
		t.Fatal("want ErrNotFound")
	}
}
