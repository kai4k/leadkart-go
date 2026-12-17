package command_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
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

func newPurchaseHandler(leads *platformtest.FakePlatformLeadRepository, accounts *platformtest.FakeLeadAccountRepository, outbox *platformtest.FakeOutbox) command.PurchaseLeadHandler {
	uow := platformtest.NewFakeUnitOfWork(accounts, leads)
	return command.NewPurchaseLeadHandler(uow, leads, accounts, platformtest.NewFakeTierReader(), outbox, nowFunc, func() string { return ids.NewV7().String() })
}

func TestPurchaseLead_HappyPath(t *testing.T) {
	t.Parallel()

	leads := platformtest.NewFakePlatformLeadRepository()
	accounts := platformtest.NewFakeLeadAccountRepository()
	outbox := platformtest.NewFakeOutbox()
	tenantID := platformlead.TenantID(ids.NewV7().String())
	leadID := seedAvailableLead(t, leads)
	seedAllowance(t, accounts, tenantID, intp(10))

	out, err := newPurchaseHandler(leads, accounts, outbox).Handle(t.Context(), command.PurchaseLeadCommand{
		PlatformLeadID: leadID, PurchasingTenantID: tenantID, PurchasingMembershipID: buyer(),
	})
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	if out.PurchaseID == "" {
		t.Error("expected non-empty PurchaseID")
	}
	// Buying is free under the allowance: nothing is charged to the wallet.
	if out.AmountPaisa != 0 {
		t.Errorf("out.AmountPaisa=%d want 0", out.AmountPaisa)
	}
	l, _ := leads.GetByID(t.Context(), leadID)
	if !platformleadtest.HasBuyer(l, tenantID) {
		t.Error("expected tenant recorded as buyer")
	}
	a, _ := accounts.GetByTenant(t.Context(), leadaccount.TenantID(tenantID.String()))
	if a.AllowanceUsed() != 1 || a.BalancePaisa() != 0 {
		t.Errorf("allowance used=%d balance=%d want 1, 0", a.AllowanceUsed(), a.BalancePaisa())
	}
	if len(outbox.Events) != 1 {
		t.Fatalf("expected 1 outbox event, got %d", len(outbox.Events))
	}
	pe, ok := outbox.Events[0].(integrationevents.LeadPurchasedV1)
	if !ok {
		t.Fatalf("expected LeadPurchasedV1, got %T", outbox.Events[0])
	}
	if pe.AmountPaisa != 0 {
		t.Errorf("AmountPaisa=%d want 0", pe.AmountPaisa)
	}
	if pe.LeadSnapshot.ContactName != "Test Pharma" {
		t.Errorf("snapshot.ContactName=%q", pe.LeadSnapshot.ContactName)
	}
}

func TestPurchaseLead_MultipleBuyersUnderLimit(t *testing.T) {
	t.Parallel()

	leads := platformtest.NewFakePlatformLeadRepository()
	accounts := platformtest.NewFakeLeadAccountRepository()
	tenantA := platformlead.TenantID(ids.NewV7().String())
	tenantB := platformlead.TenantID(ids.NewV7().String())
	leadID := seedAvailableLead(t, leads) // standard limit 6
	seedAllowance(t, accounts, tenantA, nil)
	seedAllowance(t, accounts, tenantB, nil)
	h := newPurchaseHandler(leads, accounts, platformtest.NewFakeOutbox())

	for _, tn := range []platformlead.TenantID{tenantA, tenantB} {
		if _, err := h.Handle(t.Context(), command.PurchaseLeadCommand{PlatformLeadID: leadID, PurchasingTenantID: tn, PurchasingMembershipID: buyer()}); err != nil {
			t.Fatalf("buyer %s: %v", tn, err)
		}
	}
	l, _ := leads.GetByID(t.Context(), leadID)
	if !platformleadtest.HasBuyer(l, tenantA) || !platformleadtest.HasBuyer(l, tenantB) {
		t.Error("expected both tenants recorded as buyers")
	}
}

func TestPurchaseLead_DoubleBuySameTenant_RolledBack(t *testing.T) {
	t.Parallel()

	leads := platformtest.NewFakePlatformLeadRepository()
	accounts := platformtest.NewFakeLeadAccountRepository()
	tenantID := platformlead.TenantID(ids.NewV7().String())
	leadID := seedAvailableLead(t, leads)
	seedAllowance(t, accounts, tenantID, intp(10))
	h := newPurchaseHandler(leads, accounts, platformtest.NewFakeOutbox())
	cmd := command.PurchaseLeadCommand{PlatformLeadID: leadID, PurchasingTenantID: tenantID, PurchasingMembershipID: buyer()}

	if _, err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatalf("first purchase: %v", err)
	}
	if _, err := h.Handle(t.Context(), cmd); !errors.Is(err, command.ErrLeadAlreadyPurchased) {
		t.Fatalf("expected ErrLeadAlreadyPurchased, got %v", err)
	}
	a, _ := accounts.GetByTenant(t.Context(), leadaccount.TenantID(tenantID.String()))
	if a.AllowanceUsed() != 1 {
		t.Errorf("allowance used=%d want 1 (the re-buy must roll back its use)", a.AllowanceUsed())
	}
}

func TestPurchaseLead_AccountRefusals_LeaveLeadAvailable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		seed  func(t *testing.T, a *platformtest.FakeLeadAccountRepository, tn platformlead.TenantID)
		wantE error
	}{
		{"allowance spent", func(t *testing.T, a *platformtest.FakeLeadAccountRepository, tn platformlead.TenantID) {
			seedAllowance(t, a, tn, intp(1))
			if err := a.UpdateByID(t.Context(), leadaccount.TenantID(tn.String()), func(x *leadaccount.LeadAccount) (bool, error) {
				_, err := x.Charge(ids.NewV7().String(), 50000, nowFunc())
				return true, err
			}); err != nil {
				t.Fatalf("spend: %v", err)
			}
		}, leadaccount.ErrAllowanceExhausted},
		{"no account is a paid one", func(*testing.T, *platformtest.FakeLeadAccountRepository, platformlead.TenantID) {}, leadaccount.ErrPaidModeUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			leads := platformtest.NewFakePlatformLeadRepository()
			accounts := platformtest.NewFakeLeadAccountRepository()
			tenantID := platformlead.TenantID(ids.NewV7().String())
			leadID := seedAvailableLead(t, leads)
			tc.seed(t, accounts, tenantID)

			_, err := newPurchaseHandler(leads, accounts, platformtest.NewFakeOutbox()).Handle(t.Context(), command.PurchaseLeadCommand{
				PlatformLeadID: leadID, PurchasingTenantID: tenantID, PurchasingMembershipID: buyer(),
			})
			if !errors.Is(err, tc.wantE) {
				t.Fatalf("got %v, want %v", err, tc.wantE)
			}
			l, _ := leads.GetByID(t.Context(), leadID)
			if l.PurchaseCount() != 0 {
				t.Error("lead must stay unbought on a refused purchase")
			}
		})
	}
}

func TestPurchaseLead_SoldOut_LoserNotCharged(t *testing.T) {
	t.Parallel()

	leads := platformtest.NewFakePlatformLeadRepository()
	accounts := platformtest.NewFakeLeadAccountRepository()
	tenantA := platformlead.TenantID(ids.NewV7().String())
	tenantB := platformlead.TenantID(ids.NewV7().String())
	leadID := seedLeadWithSaleLimit(t, leads, 1) // sells out after one buyer
	seedAllowance(t, accounts, tenantA, intp(10))
	seedAllowance(t, accounts, tenantB, intp(10))
	h := newPurchaseHandler(leads, accounts, platformtest.NewFakeOutbox())

	if _, err := h.Handle(t.Context(), command.PurchaseLeadCommand{PlatformLeadID: leadID, PurchasingTenantID: tenantA, PurchasingMembershipID: buyer()}); err != nil {
		t.Fatalf("first purchase: %v", err)
	}
	_, err := h.Handle(t.Context(), command.PurchaseLeadCommand{PlatformLeadID: leadID, PurchasingTenantID: tenantB, PurchasingMembershipID: buyer()})
	if !errors.Is(err, command.ErrLeadSoldOut) {
		t.Fatalf("expected ErrLeadSoldOut, got %v", err)
	}
	// The loser's allowance is untouched (the rollback-aware UoW undoes the use).
	b, err := accounts.GetByTenant(t.Context(), leadaccount.TenantID(tenantB.String()))
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if b.AllowanceUsed() != 0 {
		t.Errorf("tenantB allowance used=%d want 0", b.AllowanceUsed())
	}
}
