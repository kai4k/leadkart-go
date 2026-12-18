package query_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

func TestListWalletEntries_CursorStandsOnTheTime(t *testing.T) {
	t.Parallel()
	e := &platformtest.FakeWalletEntries{Entries: []query.WalletEntry{
		{ID: "00000000-0000-7000-8000-000000000001", Kind: "charge", At: qNow()},
		{ID: "00000000-0000-7000-8000-000000000002", Kind: "complimentary_use", At: qNow().Add(-1)},
	}}
	sort := listquery.Sort{Key: query.SortAt, Dir: listquery.Asc}
	page, err := query.NewListWalletEntriesHandler(e).Handle(t.Context(), query.ListWalletEntriesQuery{TenantID: "t", Sort: sort, PageSize: 1})
	if err != nil || len(page.Items) != 1 || !page.HasMore || e.LastCall.Limit != 2 {
		t.Fatalf("page %d more=%v limit=%d err=%v", len(page.Items), page.HasMore, e.LastCall.Limit, err)
	}
	c, err := pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListPlatformWalletEntries, "t"), sort.String(), pagination.ValueTime)
	if err != nil || !c.SortValue.Equal(page.Items[0].At) || c.ID != page.Items[0].ID {
		t.Fatalf("cursor %+v (%v)", c, err)
	}
}
