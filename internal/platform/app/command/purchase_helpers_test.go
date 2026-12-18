package command_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// seedAvailableLead inserts a fresh standard-tier PlatformLead into the fake.
func seedAvailableLead(t *testing.T, leads *platformtest.FakePlatformLeadRepository) platformlead.ID {
	t.Helper()
	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
	contactID := unverifiedcontact.ID(ids.NewV7().String())
	leadID := platformlead.ID(ids.NewV7().String())
	l, err := platformlead.NewFromUnverifiedContact(leadID, contactID, sampleForm(t), agentID, platformleadtest.Publish(), nowFunc())
	if err != nil {
		t.Fatalf("seed lead: %v", err)
	}
	if err := leads.Add(t.Context(), l); err != nil {
		t.Fatalf("seed lead persist: %v", err)
	}
	return leadID
}

// seedLeadWithSaleLimit inserts a lead carrying a per-lead sale_limit override.
func seedLeadWithSaleLimit(t *testing.T, leads *platformtest.FakePlatformLeadRepository, limit int) platformlead.ID {
	t.Helper()
	leadID := platformlead.ID(ids.NewV7().String())
	l := platformlead.UnmarshalFromDB(platformlead.Snapshot{
		ID:                     leadID,
		SourceContactID:        unverifiedcontact.ID(ids.NewV7().String()),
		Form:                   sampleForm(t),
		Tier:                   platformlead.TierStandard,
		Listing:                platformleadtest.Listing(limit),
		VerifiedAt:             nowFunc(),
		VerifiedByMembershipID: unverifiedcontact.MembershipID(ids.NewV7().String()),
		CreatedAt:              nowFunc(),
	})
	if err := leads.Add(t.Context(), l); err != nil {
		t.Fatalf("seed lead persist: %v", err)
	}
	return leadID
}

// seedAllowance gives the tenant a complimentary account with the given allowance (nil: unlimited).
func seedAllowance(t *testing.T, accounts *platformtest.FakeLeadAccountRepository, tenant platformlead.TenantID, allowance *int) {
	t.Helper()
	leadaccounttest.SeedComplimentary(t, accounts, leadaccount.TenantID(tenant.String()), allowance, nowFunc())
}

func intp(n int) *int { return &n }

func buyer() unverifiedcontact.MembershipID {
	return unverifiedcontact.MembershipID(ids.NewV7().String())
}
