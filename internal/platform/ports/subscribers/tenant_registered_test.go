package subscribers_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

var testNow = time.Date(2026, 5, 26, 12, 0, 0, 0, time.UTC)

func buildHandler(t *testing.T) (*subscribers.TenantRegisteredIngestor, *platformtest.FakeLeadAccountRepository) {
	t.Helper()
	accounts := platformtest.NewFakeLeadAccountRepository()
	cmd := command.NewInitialiseLeadAccountHandler(accounts, func() time.Time { return testNow })
	return subscribers.NewTenantRegisteredIngestor(cmd), accounts
}

// Post-cqrs (ADR 0067): the handler receives the already-decoded typed event;
// topic routing + payload decode are the EventProcessor's job.

func validEvent(tenantID uuid.UUID) *identityevents.TenantRegisteredV1 {
	return &identityevents.TenantRegisteredV1{
		TenantID:      tenantID,
		Slug:          "acme",
		LegalName:     "Acme Pharma Pvt Ltd",
		DisplayName:   "Acme",
		AdminEmail:    "owner@acme.test",
		OccurredAtUTC: testNow,
	}
}

// TestInitialiseLeadAccount_NameAndSlugFromRegistration: a registered company gets a paid, empty account named
// after its display name and slug.
func TestInitialiseLeadAccount_NameAndSlugFromRegistration(t *testing.T) {
	t.Parallel()
	h, accounts := buildHandler(t)
	tenantID := uuid.New()

	if err := h.Handle(t.Context(), validEvent(tenantID)); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	a, err := accounts.GetByTenant(t.Context(), leadaccount.TenantID(tenantID.String()))
	if err != nil {
		t.Fatalf("GetByTenant: %v", err)
	}
	if a.CompanyName() != "Acme" || a.CompanySlug() != "acme" {
		t.Errorf("name=%q slug=%q, want Acme / acme", a.CompanyName(), a.CompanySlug())
	}
	if a.Entitlement().Mode != leadaccount.ModePaid || a.BalancePaisa() != 0 {
		t.Errorf("mode=%s balance=%d, want a paid, empty account", a.Entitlement().Mode, a.BalancePaisa())
	}
}

func TestTenantRegisteredIngestor_ReplayKeepsTheEntitlement(t *testing.T) {
	t.Parallel()
	h, accounts := buildHandler(t)
	evt := validEvent(uuid.New())
	tenant := leadaccount.TenantID(evt.TenantID.String())

	if err := h.Handle(t.Context(), evt); err != nil {
		t.Fatalf("first: %v", err)
	}
	// Staff grant an allowance, then the registration is redelivered.
	n := 5
	e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, &n, nil, nil, leadaccount.BusinessDay(testNow))
	if err != nil {
		t.Fatalf("entitlement: %v", err)
	}
	if err := accounts.UpdateByID(t.Context(), tenant, func(a *leadaccount.LeadAccount) (bool, error) {
		return true, a.ChangeEntitlement(e, "0192f7a0-0000-7000-8000-000000000001", "grant", testNow)
	}); err != nil {
		t.Fatalf("set entitlement: %v", err)
	}
	if err := h.Handle(t.Context(), evt); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if got := len(accounts.Store); got != 1 {
		t.Errorf("accounts: %d want 1", got)
	}
	a, _ := accounts.GetByTenant(t.Context(), tenant)
	if a.Entitlement().Mode != leadaccount.ModeComplimentary {
		t.Errorf("mode=%s after replay, want the staff-set complimentary entitlement kept", a.Entitlement().Mode)
	}
}

func TestRenameLeadAccount_UsesNewDisplayName(t *testing.T) {
	t.Parallel()
	h, accounts := buildHandler(t)
	evt := validEvent(uuid.New())
	if err := h.Handle(t.Context(), evt); err != nil {
		t.Fatalf("register: %v", err)
	}
	rename := subscribers.NewTenantProfileUpdatedIngestor(command.NewRenameLeadAccountHandler(accounts))

	err := rename.Handle(t.Context(), &identityevents.TenantProfileUpdatedV1{
		TenantID: evt.TenantID, OldDisplayName: "Acme", NewDisplayName: "Acme Lifesciences", OccurredAtUTC: testNow,
	})
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	a, _ := accounts.GetByTenant(t.Context(), leadaccount.TenantID(evt.TenantID.String()))
	if a.CompanyName() != "Acme Lifesciences" || a.CompanySlug() != "acme" {
		t.Errorf("name=%q slug=%q, want the new name and the same slug", a.CompanyName(), a.CompanySlug())
	}
}

func TestRenameLeadAccount_MissingAccountIsRetried(t *testing.T) {
	t.Parallel()
	_, accounts := buildHandler(t)
	rename := subscribers.NewTenantProfileUpdatedIngestor(command.NewRenameLeadAccountHandler(accounts))
	err := rename.Handle(t.Context(), &identityevents.TenantProfileUpdatedV1{TenantID: uuid.New(), NewDisplayName: "X", OccurredAtUTC: testNow})
	if err == nil {
		t.Fatal("a rename before the registration was handled must fail so the router retries")
	}
}
