package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
)

func TestSetEntitlement_RecordsWhoAndWhy(t *testing.T) {
	t.Parallel()
	accounts := leadaccounttest.NewFakeRepository()
	tenant := leadaccount.TenantID(ids.NewV7().String())
	leadaccounttest.SeedComplimentary(t, accounts, tenant, nil, nowFunc())
	staff := ids.NewV7().String()
	allowance, cap := 25, 5
	ends := nowFunc().AddDate(0, 1, 0)

	err := command.NewSetEntitlementHandler(accounts, noCompanies{}, nowFunc).Handle(t.Context(), command.SetEntitlementCommand{
		TenantID: tenant, Mode: leadaccount.ModeComplimentary, AllowanceTotal: &allowance, EndsOn: &ends, DailyCap: &cap,
		ByPerson: staff, Reason: "pilot extension",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	got, _ := accounts.GetByTenant(t.Context(), tenant)
	e := got.Entitlement()
	if e.AllowanceTotal == nil || *e.AllowanceTotal != 25 || e.DailyCap == nil || *e.DailyCap != 5 || e.EndsOn == nil {
		t.Fatalf("entitlement = %+v", e)
	}
	if got.EntitlementSetBy() != staff || got.EntitlementSetAt() == nil {
		t.Fatalf("who = %q at %v", got.EntitlementSetBy(), got.EntitlementSetAt())
	}
	if len(accounts.DrainedEvents) == 0 {
		t.Fatal("no EntitlementSetEvent drained")
	}
	if ev, ok := accounts.DrainedEvents[len(accounts.DrainedEvents)-1].(leadaccount.EntitlementSetEvent); !ok || ev.Reason != "pilot extension" || ev.SetBy != staff {
		t.Fatalf("event = %+v", accounts.DrainedEvents[len(accounts.DrainedEvents)-1])
	}
}

func TestSetEntitlement_RefusalsNameTheirField(t *testing.T) {
	t.Parallel()
	accounts := leadaccounttest.NewFakeRepository()
	tenant := leadaccount.TenantID(ids.NewV7().String())
	leadaccounttest.SeedComplimentary(t, accounts, tenant, nil, nowFunc())
	h := command.NewSetEntitlementHandler(accounts, noCompanies{}, nowFunc)
	zero := 0
	yesterday := nowFunc().AddDate(0, 0, -2)
	staff := ids.NewV7().String()
	for _, tc := range []struct {
		name  string
		cmd   command.SetEntitlementCommand
		field string
	}{
		{"allowance 0", command.SetEntitlementCommand{Mode: leadaccount.ModeComplimentary, AllowanceTotal: &zero, Reason: "x"}, "allowance_total"},
		{"cap 0", command.SetEntitlementCommand{Mode: leadaccount.ModeComplimentary, DailyCap: &zero, Reason: "x"}, "daily_cap"},
		{"ended", command.SetEntitlementCommand{Mode: leadaccount.ModeComplimentary, EndsOn: &yesterday, Reason: "x"}, "ends_on"},
		{"mode", command.SetEntitlementCommand{Mode: "free", Reason: "x"}, "mode"},
		{"no reason", command.SetEntitlementCommand{Mode: leadaccount.ModeComplimentary, Reason: "  "}, "reason"},
	} {
		tc.cmd.TenantID, tc.cmd.ByPerson = tenant, staff
		err := h.Handle(t.Context(), tc.cmd)
		fe, ok := fieldcheck.Of(err)
		if !errors.Is(err, leadaccount.ErrInvalid) || !ok || fe.Field != tc.field {
			t.Errorf("%s: err = %v (field %v), want a refusal of %q", tc.name, err, fe, tc.field)
		}
	}
}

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
