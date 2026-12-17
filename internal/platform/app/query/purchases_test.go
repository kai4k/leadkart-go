package query_test

import (
	"context"
	"errors"
	"github.com/google/go-cmp/cmp"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

type onePurchase struct{ s platformlead.PurchaseSnapshot }

func (r onePurchase) GetPurchase(_ context.Context, tenant platformlead.TenantID, id platformlead.PurchaseID) (query.PurchaseRecord, error) {
	if r.s.ID != id || r.s.TenantID != tenant {
		return query.PurchaseRecord{}, platformlead.ErrPurchaseNotFound
	}
	return query.PurchaseRecord{Purchase: r.s}, nil
}

func pendingPurchase(requested time.Time) platformlead.PurchaseSnapshot {
	return platformlead.PurchaseSnapshot{
		ID: platformlead.PurchaseID(ids.NewV7().String()), LeadID: platformlead.ID(ids.NewV7().String()),
		TenantID:     platformlead.TenantID(ids.NewV7().String()),
		MembershipID: unverifiedcontact.MembershipID(ids.NewV7().String()),
		State:        platformlead.PurchasePending, ListPricePaisa: 50000, PurchasedAt: requested, RequestedAt: requested,
	}
}

func TestGetPurchase_StalledIsDerivedFromTheClock(t *testing.T) {
	t.Parallel()
	requested := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	s := pendingPurchase(requested)
	for name, tc := range map[string]struct {
		now  time.Time
		want bool
	}{
		"just requested":      {requested.Add(time.Second), false},
		"past the stall time": {requested.Add(messaging.SagaStallAfter + time.Second), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := query.NewGetPurchaseHandler(onePurchase{s}, func() time.Time { return tc.now })
			v, err := h.Handle(t.Context(), query.GetPurchaseQuery{TenantID: s.TenantID, PurchaseID: s.ID})
			if err != nil || v.State != "pending" || v.Stalled != tc.want {
				t.Fatalf("view = %+v err = %v, want pending with stalled=%v", v, err, tc.want)
			}
		})
	}
}

func TestGetPurchase_ASettledPurchaseIsNeverStalled(t *testing.T) {
	t.Parallel()
	s := pendingPurchase(time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC))
	s.State = platformlead.PurchaseConfirmed
	h := query.NewGetPurchaseHandler(onePurchase{s}, func() time.Time { return s.PurchasedAt.Add(24 * time.Hour) })
	v, err := h.Handle(t.Context(), query.GetPurchaseQuery{TenantID: s.TenantID, PurchaseID: s.ID})
	if err != nil || v.Stalled {
		t.Fatalf("view = %+v err = %v, want not stalled", v, err)
	}
}

func TestGetPurchase_OnlyTheCompanysOwnAndOnlyTheRequestersWithoutReadAll(t *testing.T) {
	t.Parallel()
	s := pendingPurchase(time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC))
	h := query.NewGetPurchaseHandler(onePurchase{s}, func() time.Time { return s.PurchasedAt })

	other := platformlead.TenantID(ids.NewV7().String())
	if _, err := h.Handle(t.Context(), query.GetPurchaseQuery{TenantID: other, PurchaseID: s.ID}); !errors.Is(err, platformlead.ErrPurchaseNotFound) {
		t.Errorf("another company's read = %v, want ErrPurchaseNotFound", err)
	}
	colleague := unverifiedcontact.MembershipID(ids.NewV7().String())
	if _, err := h.Handle(t.Context(), query.GetPurchaseQuery{TenantID: s.TenantID, PurchaseID: s.ID, OnlyMember: &colleague}); !errors.Is(err, platformlead.ErrPurchaseNotFound) {
		t.Errorf("a colleague's own-only read = %v, want ErrPurchaseNotFound", err)
	}
	if _, err := h.Handle(t.Context(), query.GetPurchaseQuery{TenantID: s.TenantID, PurchaseID: s.ID, OnlyMember: &s.MembershipID}); err != nil {
		t.Errorf("the requester's own-only read = %v, want the purchase", err)
	}
}

func TestGetPurchase_ShowsTheLeadMaskedAndTheCrmLink(t *testing.T) {
	t.Parallel()
	s := pendingPurchase(time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC))
	s.State = platformlead.PurchaseConfirmed
	rec := query.PurchaseRecord{
		Purchase: s, CrmLeadID: "crm-1", CrmLinkedExisting: true,
		Lead: &query.LeadFacts{ContactName: "Ramesh Medical Stores", City: "Pune", District: "Pune", State: "MH", Tier: "gold"},
	}
	h := query.NewGetPurchaseHandler(recordReader{rec}, func() time.Time { return s.PurchasedAt })
	v, err := h.Handle(t.Context(), query.GetPurchaseQuery{TenantID: s.TenantID, PurchaseID: s.ID})
	if err != nil {
		t.Fatal(err)
	}
	want := &query.PurchaseLead{MaskedName: "R*** Medical Stores", City: "Pune", District: "Pune", State: "MH", Tier: "gold"}
	if diff := cmp.Diff(want, v.Lead); diff != "" {
		t.Errorf("lead (-want +got):\n%s", diff)
	}
	if v.CrmLeadID != "crm-1" || !v.CrmLinkedExisting {
		t.Errorf("crm link = %q %v", v.CrmLeadID, v.CrmLinkedExisting)
	}
}

type recordReader struct{ r query.PurchaseRecord }

func (r recordReader) GetPurchase(context.Context, platformlead.TenantID, platformlead.PurchaseID) (query.PurchaseRecord, error) {
	return r.r, nil
}

// The stall clock runs from the last request, not from the purchase: a purchase tried again just now is not stalled.
func TestGetPurchase_StalledCountsFromTheLastRequest(t *testing.T) {
	t.Parallel()
	requested := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	s := pendingPurchase(requested)
	now := requested.Add(2 * messaging.SagaStallAfter)
	s.RequestedAt = now.Add(-time.Second)
	h := query.NewGetPurchaseHandler(onePurchase{s}, func() time.Time { return now })
	v, err := h.Handle(t.Context(), query.GetPurchaseQuery{TenantID: s.TenantID, PurchaseID: s.ID})
	if err != nil || v.Stalled {
		t.Fatalf("view = %+v err = %v, want a purchase retried a second ago not stalled", v, err)
	}
}
