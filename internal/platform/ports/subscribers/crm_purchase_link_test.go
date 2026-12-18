package subscribers_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

// A purchased lead of the platform with one confirmed purchase, in the fake repository.
func confirmedPurchaseFixture(t *testing.T) (*platformleadtest.FakeRepository, platformlead.ID, platformlead.PurchaseID, uuid.UUID) {
	t.Helper()
	repo := platformleadtest.NewFakeRepository()
	form, err := leadform.New(leadform.Input{
		ContactName: "Linked Pharma", MobileE164: "+919811100555", Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: leadform.BusinessTypePCD, MedicineSystem: leadform.MedicineSystemAllopathic,
		OrderValue: leadform.OrderValueUpto25000, BuyTimeline: leadform.BuyTimelineWithin15Days,
	})
	require.NoError(t, err)
	leadID := platformlead.ID(ids.NewV7().String())
	l, err := platformlead.NewFromUnverifiedContact(leadID, unverifiedcontact.ID(ids.NewV7().String()), form,
		unverifiedcontact.MembershipID(ids.NewV7().String()), platformleadtest.Publish(), testNow)
	require.NoError(t, err)
	purchase := platformlead.PurchaseID(ids.NewV7().String())
	buyerTenant := uuid.New()
	require.NoError(t, l.RequestPurchase(purchase, platformlead.TenantID(buyerTenant.String()), unverifiedcontact.MembershipID(ids.NewV7().String()), testNow))
	_, err = l.ConfirmPurchase(purchase, "complimentary", 0, testNow)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), l))
	return repo, leadID, purchase, buyerTenant
}

func TestLinkPurchaseOnCrmLeadRegistered_LinksOnlyThePurchasedItems(t *testing.T) {
	t.Parallel()
	repo, leadID, purchase, tenantID := confirmedPurchaseFixture(t)
	h := subscribers.NewLinkPurchaseOnCrmLeadRegistered(command.NewLinkPurchaseToCrmHandler(repo, repo))
	crmLead := uuid.New()
	ev := &crmevents.LeadsRegisteredV1{TenantIDClaim: tenantID, Source: "purchased", OccurredAtUTC: testNow, Items: []crmevents.RegisteredLead{
		{LeadID: uuid.New()}, // a lead typed in by hand: no purchase
		{LeadID: crmLead, PurchaseID: uuid.MustParse(purchase.String())},
		{LeadID: uuid.New(), PurchaseID: uuid.New()}, // a purchase the platform does not know: acknowledged
	}}
	require.NoError(t, h.Handle(t.Context(), ev))
	require.NoError(t, h.Handle(t.Context(), ev), "a redelivery changes nothing")

	l, _ := repo.GetByID(t.Context(), leadID)
	p, _ := l.Purchase(purchase)
	require.Equal(t, crmLead.String(), p.CRMLeadID())
	require.False(t, p.CRMLinkedExisting())
}

func TestLinkPurchaseOnCrmPurchaseAttached_LinksTheExistingLead(t *testing.T) {
	t.Parallel()
	repo, leadID, purchase, tenantID := confirmedPurchaseFixture(t)
	h := subscribers.NewLinkPurchaseOnCrmPurchaseAttached(command.NewLinkPurchaseToCrmHandler(repo, repo))
	held := uuid.New()
	require.NoError(t, h.Handle(t.Context(), &crmevents.CrmPurchaseAttachedV1{
		TenantIDClaim: tenantID, PurchaseID: uuid.MustParse(purchase.String()), PlatformLeadID: uuid.MustParse(leadID.String()), LeadID: held, OccurredAtUTC: testNow,
	}))
	l, _ := repo.GetByID(t.Context(), leadID)
	p, _ := l.Purchase(purchase)
	require.Equal(t, held.String(), p.CRMLeadID())
	require.True(t, p.CRMLinkedExisting())
}
