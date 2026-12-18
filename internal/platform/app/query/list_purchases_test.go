package query_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

func purchaseRec(id string, state platformlead.PurchaseState, at time.Time) query.PurchaseRecord {
	return query.PurchaseRecord{Purchase: platformlead.PurchaseSnapshot{ID: platformlead.PurchaseID(id), State: state, PurchasedAt: at, RequestedAt: at}}
}

func TestListPurchases_CursorStandsOnTheTimeAndAskForOneMore(t *testing.T) {
	t.Parallel()
	p := &platformtest.FakePurchases{Records: []query.PurchaseRecord{
		purchaseRec("00000000-0000-7000-8000-000000000001", platformlead.PurchaseConfirmed, qNow()),
		purchaseRec("00000000-0000-7000-8000-000000000002", platformlead.PurchaseConfirmed, qNow().Add(-time.Hour)),
		purchaseRec("00000000-0000-7000-8000-000000000003", platformlead.PurchaseConfirmed, qNow().Add(-2*time.Hour)),
	}}
	sort := listquery.Sort{Key: query.SortPurchasedAt, Dir: listquery.Desc}
	page, err := query.NewListPurchasesHandler(p, qNow).Handle(t.Context(), query.ListPurchasesQuery{TenantID: "t", Sort: sort, PageSize: 2})
	if err != nil || len(page.Items) != 2 || !page.HasMore || p.LastCall.Limit != 3 {
		t.Fatalf("page %d more=%v limit=%d err=%v", len(page.Items), page.HasMore, p.LastCall.Limit, err)
	}
	c, err := pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListPlatformPurchases, "t"), sort.String(), pagination.ValueTime)
	if err != nil || !c.SortValue.Equal(page.Items[1].PurchasedAt) || c.ID != page.Items[1].ID {
		t.Fatalf("cursor %+v (%v), want it on the second row", c, err)
	}
}

// A purchase still pending long after it was requested says so on every read of the list, as the single read does.
func TestListPurchases_StalledIsDerivedOnEveryRead(t *testing.T) {
	t.Parallel()
	old := qNow().Add(-messaging.SagaStallAfter - time.Minute)
	p := &platformtest.FakePurchases{Records: []query.PurchaseRecord{
		purchaseRec("00000000-0000-7000-8000-000000000001", platformlead.PurchasePending, old),
		purchaseRec("00000000-0000-7000-8000-000000000002", platformlead.PurchasePending, qNow()),
	}}
	page, err := query.NewListPurchasesHandler(p, qNow).Handle(t.Context(), query.ListPurchasesQuery{TenantID: "t", Sort: listquery.Sort{Key: query.SortPurchasedAt, Dir: listquery.Desc}, PageSize: 10})
	if err != nil || !page.Items[0].Stalled || page.Items[1].Stalled {
		t.Fatalf("stalled = %v, %v (%v), want the old one only", page.Items[0].Stalled, page.Items[1].Stalled, err)
	}
}
