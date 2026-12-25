package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
)

func TestSetEntitlement_UnknownCompanyIsNotFound(t *testing.T) {
	t.Parallel()
	err := command.NewSetEntitlementHandler(leadaccounttest.NewFakeRepository(), noCompanies{}, nowFunc).Handle(t.Context(), command.SetEntitlementCommand{
		TenantID: leadaccount.TenantID(ids.NewV7().String()), Mode: leadaccount.ModePaid, ByPerson: ids.NewV7().String(), Reason: "x",
	})
	if !errors.Is(err, leadaccount.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

var _ = time.Second

// noCompanies is a directory that knows no company.
type noCompanies struct{}

func (noCompanies) Company(context.Context, leadaccount.TenantID) (command.CompanyRef, error) {
	return command.CompanyRef{}, command.ErrCompanyNotFound
}

type oneCompany struct {
	id  leadaccount.TenantID
	ref command.CompanyRef
}

func (c oneCompany) Company(_ context.Context, id leadaccount.TenantID) (command.CompanyRef, error) {
	if id != c.id {
		return command.CompanyRef{}, command.ErrCompanyNotFound
	}
	return c.ref, nil
}

// A registered company whose account was never made (the registration event was lost) is not stuck: staff setting its
// entitlement creates the account, named from the company, and sets the entitlement on it.
func TestSetEntitlement_CreatesTheAccountOfARegisteredCompany(t *testing.T) {
	t.Parallel()
	accounts := leadaccounttest.NewFakeRepository()
	tenant := leadaccount.TenantID(ids.NewV7().String())
	dir := oneCompany{id: tenant, ref: command.CompanyRef{Name: "Acme Pharma", Slug: "acme"}}
	allowance := 5

	err := command.NewSetEntitlementHandler(accounts, dir, nowFunc).Handle(t.Context(), command.SetEntitlementCommand{
		TenantID: tenant, Mode: leadaccount.ModeComplimentary, AllowanceTotal: &allowance, ByPerson: ids.NewV7().String(), Reason: "recovery",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	got, err := accounts.GetByTenant(t.Context(), tenant)
	if err != nil || got.CompanyName() != "Acme Pharma" || got.CompanySlug() != "acme" {
		t.Fatalf("account = %v, %v; want one named from the company", got, err)
	}
	if e := got.Entitlement(); e.Mode != leadaccount.ModeComplimentary || e.AllowanceTotal == nil || *e.AllowanceTotal != 5 {
		t.Fatalf("entitlement = %+v", e)
	}
}
