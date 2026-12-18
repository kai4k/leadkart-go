package command_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
)

func TestInitialiseLeadAccount_CreatesPaidEmptyAccountWithNameAndSlug(t *testing.T) {
	t.Parallel()
	accounts := leadaccounttest.NewFakeRepository()
	tenantID := leadaccount.TenantID(ids.NewV7().String())

	out, err := command.NewInitialiseLeadAccountHandler(accounts, nowFunc).Handle(t.Context(),
		command.InitialiseLeadAccountCommand{TenantID: tenantID, CompanyName: "Acme Pharma", CompanySlug: "acme-pharma"})
	if err != nil || out.AlreadyExisted {
		t.Fatalf("Handle = %+v, %v", out, err)
	}
	got, err := accounts.GetByTenant(t.Context(), tenantID)
	if err != nil {
		t.Fatalf("GetByTenant: %v", err)
	}
	if got.CompanyName() != "Acme Pharma" || got.CompanySlug() != "acme-pharma" || got.Entitlement().Mode != leadaccount.ModePaid || got.BalancePaisa() != 0 {
		t.Fatalf("account = %q %q %v %d", got.CompanyName(), got.CompanySlug(), got.Entitlement().Mode, got.BalancePaisa())
	}
}

func TestInitialiseLeadAccount_ReplayKeepsTheEntitlement(t *testing.T) {
	t.Parallel()
	accounts := leadaccounttest.NewFakeRepository()
	tenantID := leadaccount.TenantID(ids.NewV7().String())
	h := command.NewInitialiseLeadAccountHandler(accounts, nowFunc)
	cmd := command.InitialiseLeadAccountCommand{TenantID: tenantID, CompanyName: "Acme", CompanySlug: "acme"}
	if _, err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	// staff set an allowance, then the registration event is delivered again
	if err := accounts.UpdateByID(t.Context(), tenantID, func(a *leadaccount.LeadAccount) (bool, error) {
		e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, nil, nil, nil, nowFunc())
		if err != nil {
			return false, err
		}
		return true, a.ChangeEntitlement(e, ids.NewV7().String(), "pilot", nowFunc())
	}); err != nil {
		t.Fatal(err)
	}
	out, err := h.Handle(t.Context(), cmd)
	if err != nil || !out.AlreadyExisted {
		t.Fatalf("replay = %+v, %v; want AlreadyExisted", out, err)
	}
	got, _ := accounts.GetByTenant(t.Context(), tenantID)
	if got.Entitlement().Mode != leadaccount.ModeComplimentary {
		t.Fatal("a replayed registration must not reset the entitlement")
	}
}

func TestInitialiseLeadAccount_RejectsABadTenantOrName(t *testing.T) {
	t.Parallel()
	h := command.NewInitialiseLeadAccountHandler(leadaccounttest.NewFakeRepository(), nowFunc)
	for _, cmd := range []command.InitialiseLeadAccountCommand{
		{TenantID: "", CompanyName: "A", CompanySlug: "a"},
		{TenantID: leadaccount.TenantID(ids.NewV7().String()), CompanyName: "", CompanySlug: "a"},
	} {
		if _, err := h.Handle(t.Context(), cmd); !errors.Is(err, leadaccount.ErrInvalid) {
			t.Errorf("Handle(%+v) = %v, want ErrInvalid", cmd, err)
		}
	}
}

func TestRenameLeadAccount_UsesTheNewDisplayName(t *testing.T) {
	t.Parallel()
	accounts := leadaccounttest.NewFakeRepository()
	tenantID := leadaccount.TenantID(ids.NewV7().String())
	if _, err := command.NewInitialiseLeadAccountHandler(accounts, nowFunc).Handle(t.Context(),
		command.InitialiseLeadAccountCommand{TenantID: tenantID, CompanyName: "Acme", CompanySlug: "acme"}); err != nil {
		t.Fatal(err)
	}
	if err := command.NewRenameLeadAccountHandler(accounts).Handle(t.Context(),
		command.RenameLeadAccountCommand{TenantID: tenantID, NewName: "Acme Pharma Pvt"}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	got, _ := accounts.GetByTenant(t.Context(), tenantID)
	if got.CompanyName() != "Acme Pharma Pvt" || got.CompanySlug() != "acme" {
		t.Fatalf("name %q slug %q", got.CompanyName(), got.CompanySlug())
	}
}
