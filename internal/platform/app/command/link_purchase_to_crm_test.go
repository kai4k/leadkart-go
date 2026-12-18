package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// confirmedPurchase buys a lead for a fresh company and confirms it as the account's charge would.
func confirmedPurchase(t *testing.T, f sagaFixture) (platformlead.ID, platformlead.PurchaseID) {
	t.Helper()
	leadID := seedAvailableLead(t, f.leads)
	out, err := f.request.Handle(t.Context(), command.RequestPurchaseCommand{PlatformLeadID: leadID, TenantID: platformlead.TenantID(ids.NewV7().String()), MembershipID: buyer()})
	require.NoError(t, err)
	require.NoError(t, f.confirm.Handle(t.Context(), command.ConfirmPurchaseCommand{PlatformLeadID: leadID, PurchaseID: out.PurchaseID, PricingMode: "complimentary"}))
	return leadID, out.PurchaseID
}

func TestLinkPurchaseToCrm_FromBothEvents(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	link := command.NewLinkPurchaseToCrmHandler(f.leads, f.leads)

	// the registration names only the purchase: the lead is found through it
	leadA, purchaseA := confirmedPurchase(t, f)
	crmA := ids.NewV7().String()
	require.NoError(t, link.Handle(t.Context(), command.LinkPurchaseToCrmCommand{PurchaseID: purchaseA, CrmLeadID: crmA}))
	l, _ := f.leads.GetByID(t.Context(), leadA)
	p, _ := l.Purchase(purchaseA)
	require.Equal(t, crmA, p.CRMLeadID())
	require.False(t, p.CRMLinkedExisting())

	// the attach names the platform lead too, and says the CRM lead was the company's already
	leadB, purchaseB := confirmedPurchase(t, f)
	crmB := ids.NewV7().String()
	require.NoError(t, link.Handle(t.Context(), command.LinkPurchaseToCrmCommand{PurchaseID: purchaseB, PlatformLeadID: leadB, CrmLeadID: crmB, Existing: true}))
	l, _ = f.leads.GetByID(t.Context(), leadB)
	p, _ = l.Purchase(purchaseB)
	require.Equal(t, crmB, p.CRMLeadID())
	require.True(t, p.CRMLinkedExisting())
}

func TestLinkPurchaseToCrm_ReplayWritesNothing(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	link := command.NewLinkPurchaseToCrmHandler(f.leads, f.leads)
	_, purchase := confirmedPurchase(t, f)
	cmd := command.LinkPurchaseToCrmCommand{PurchaseID: purchase, CrmLeadID: ids.NewV7().String(), Existing: true}
	require.NoError(t, link.Handle(t.Context(), cmd))
	before := len(f.leads.DrainedEvents)
	require.NoError(t, link.Handle(t.Context(), cmd))
	require.NoError(t, link.Handle(t.Context(), command.LinkPurchaseToCrmCommand{PurchaseID: purchase, CrmLeadID: ids.NewV7().String()}), "a later report does not move the link")
	require.Len(t, f.leads.DrainedEvents, before)
}

func TestLinkPurchaseToCrm_AnUnknownPurchaseIsSkipped(t *testing.T) {
	t.Parallel()
	f := newSaga(t)
	link := command.NewLinkPurchaseToCrmHandler(f.leads, f.leads)
	err := link.Handle(t.Context(), command.LinkPurchaseToCrmCommand{PurchaseID: platformlead.PurchaseID(ids.NewV7().String()), CrmLeadID: ids.NewV7().String()})
	require.ErrorIs(t, err, command.ErrPurchaseUnknown, "the subscriber acknowledges it: a retry cannot make the purchase appear")
}
