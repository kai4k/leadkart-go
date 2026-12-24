package query_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
)

var noon = time.Date(2026, 12, 17, 6, 30, 0, 0, time.UTC) // 12:00 IST

func ip(n int) *int { return &n }

func TestGetLeadAccount_ReadsTodayInIst(t *testing.T) {
	t.Parallel()
	accounts := leadaccounttest.NewFakeRepository()
	tenantID := leadaccount.TenantID(ids.NewV7().String())
	a, _ := leadaccount.NewForTenant(tenantID, "Acme", "acme", noon)
	e, _ := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, ip(10), nil, ip(3), leadaccount.BusinessDay(noon))
	if err := a.ChangeEntitlement(e, ids.NewV7().String(), "pilot", noon); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Charge(ids.NewV7().String(), 50000, noon); err != nil {
		t.Fatal(err)
	}
	if err := accounts.Add(t.Context(), a); err != nil {
		t.Fatal(err)
	}

	got, err := query.NewGetLeadAccountHandler(accounts, func() time.Time { return noon }).Handle(t.Context(), query.GetLeadAccountQuery{TenantID: tenantID})
	if err != nil {
		t.Fatal(err)
	}
	if got.UsedToday != 1 || got.AllowanceUsed != 1 || got.CompanyName != "Acme" || got.CompanySlug != "acme" || got.Mode != "complimentary" {
		t.Fatalf("view = %+v", got)
	}
	tomorrow, _ := query.NewGetLeadAccountHandler(accounts, func() time.Time { return noon.Add(24 * time.Hour) }).Handle(t.Context(), query.GetLeadAccountQuery{TenantID: tenantID})
	if tomorrow.UsedToday != 0 || tomorrow.AllowanceUsed != 1 {
		t.Fatalf("the next IST day counts used today 0, used %d today %d", tomorrow.AllowanceUsed, tomorrow.UsedToday)
	}
}

func TestGetLeadAccount_NoAccountIsPaid(t *testing.T) {
	t.Parallel()
	got, err := query.NewGetLeadAccountHandler(leadaccounttest.NewFakeRepository(), func() time.Time { return noon }).
		Handle(t.Context(), query.GetLeadAccountQuery{TenantID: leadaccount.TenantID(ids.NewV7().String())})
	if err != nil || got.Mode != "paid" || got.Block(leadaccount.BusinessDay(noon)) != "paid_mode_unavailable" {
		t.Fatalf("view = %+v, %v: a company without an account is a paid one", got, err)
	}
}
