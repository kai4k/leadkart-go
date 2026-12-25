package command_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
)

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
