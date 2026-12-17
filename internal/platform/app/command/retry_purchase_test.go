package command_test

import (
	"errors"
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

func TestRetryPurchase_RefusesWhatIsNotPendingOrNotTheirs(t *testing.T) {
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
	if err := f.confirm.Handle(t.Context(), command.ConfirmPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, PricingMode: "complimentary"}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if err := f.retry.Handle(t.Context(), command.RetryPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, TenantID: tenant}); !errors.Is(err, platformlead.ErrPurchaseSettled) {
		t.Errorf("retry of a confirmed purchase = %v, want ErrPurchaseSettled", err)
	}
	if got := len(eventsOf[integrationevents.LeadPurchaseRequestedV1](f)); got != 0 {
		t.Errorf("%d requests re-sent, want none", got)
	}
}
