package command_test

import (
	"errors"
	"github.com/google/go-cmp/cmp"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// A pending purchase whose request never arrived is asked again by its id: the same purchase, the same price, the same
// buyer, and nothing else changes.
func TestRetryPurchase_ResendsThePendingRequestByItsID(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	tenant := platformlead.TenantID(ids.NewV7().String())
	member := buyer()
	out, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: member, ConfirmInCrm: true})
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	if err := f.retry.Handle(t.Context(), command.RetryPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, TenantID: tenant}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	sent := eventsOf[integrationevents.LeadPurchaseRequestedV1](f)
	if len(sent) != 1 || sent[0].PurchaseID != out.PurchaseID.String() || sent[0].RequestedByMembershipID != member.String() || !sent[0].ConfirmInCrm {
		t.Fatalf("re-sent requests = %+v, want one for the same purchase, buyer and flags", sent)
	}
	l, _ := f.leads.GetByID(t.Context(), leadID)
	if l.PurchaseCount() != 1 {
		t.Errorf("purchase count = %d, want 1: a retry takes no slot", l.PurchaseCount())
	}
}

func TestRetryPurchase_RefusesWhatIsNotTheirsOrFailed(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	tenant := platformlead.TenantID(ids.NewV7().String())
	out, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: buyer()})
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	other := platformlead.TenantID(ids.NewV7().String())
	if err := f.retry.Handle(t.Context(), command.RetryPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, TenantID: other}); !errors.Is(err, platformlead.ErrPurchaseNotFound) {
		t.Errorf("another company's retry = %v, want ErrPurchaseNotFound", err)
	}
	if err := f.fail.Handle(t.Context(), command.FailPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, Code: "allowance_exhausted"}); err != nil {
		t.Fatalf("fail: %v", err)
	}
	if err := f.retry.Handle(t.Context(), command.RetryPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, TenantID: tenant}); !errors.Is(err, platformlead.ErrPurchaseSettled) {
		t.Errorf("retry of a failed purchase = %v, want ErrPurchaseSettled", err)
	}
	if got := len(eventsOf[integrationevents.LeadPurchaseRequestedV1](f)); got != 0 {
		t.Errorf("%d requests re-sent, want none", got)
	}
}

// A confirmed purchase whose lead never reached the buyer's CRM is healed by Try again: the recorded purchase is published
// again, with the confirmed time, the mode and the amount it was confirmed with.
func TestRetryPurchase_ARepeatedConfirmPublishesTheLeadAgain(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	leadID := seedAvailableLead(t, f.leads)
	tenant := platformlead.TenantID(ids.NewV7().String())
	out, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: tenant, MembershipID: buyer()})
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if err := f.confirm.Handle(t.Context(), command.ConfirmPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, PricingMode: "complimentary"}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	first := eventsOf[integrationevents.LeadPurchasedV1](f)
	if len(first) != 1 {
		t.Fatalf("%d lead-purchased events after the confirm, want 1", len(first))
	}

	if err := f.retry.Handle(t.Context(), command.RetryPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, TenantID: tenant}); err != nil {
		t.Fatalf("retry of a confirmed purchase: %v", err)
	}
	all := eventsOf[integrationevents.LeadPurchasedV1](f)
	if len(all) != 2 || all[1].PurchaseID != first[0].PurchaseID || all[1].PricingMode != "complimentary" || !all[1].PurchasedAt.Equal(first[0].PurchasedAt) || cmp.Diff(first[0].LeadSnapshot, all[1].LeadSnapshot) != "" {
		t.Fatalf("lead-purchased events = %+v, want the same purchase published again", all)
	}
	if got := len(eventsOf[integrationevents.LeadPurchaseRequestedV1](f)); got != 0 {
		t.Errorf("%d requests re-sent for a confirmed purchase, want none", got)
	}
}
