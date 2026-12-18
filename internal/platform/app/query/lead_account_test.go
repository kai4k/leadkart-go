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

func day(y int, m time.Month, d int) *time.Time {
	t := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return &t
}

func TestLeadAccountView_Block(t *testing.T) {
	t.Parallel()
	today := leadaccount.BusinessDay(noon)
	tests := []struct {
		name string
		v    query.LeadAccountView
		want string
	}{
		{"paid account", query.LeadAccountView{Mode: "paid"}, "paid_mode_unavailable"},
		{"complimentary unlimited", query.LeadAccountView{Mode: "complimentary"}, ""},
		{"within allowance", query.LeadAccountView{Mode: "complimentary", AllowanceTotal: ip(5), AllowanceUsed: 4}, ""},
		{"allowance used up", query.LeadAccountView{Mode: "complimentary", AllowanceTotal: ip(5), AllowanceUsed: 5}, "allowance_exhausted"},
		{"daily cap reached", query.LeadAccountView{Mode: "complimentary", DailyCap: ip(2), UsedToday: 2}, "daily_cap_reached"},
		{"ends today is inclusive", query.LeadAccountView{Mode: "complimentary", EndsOn: day(2026, 12, 17)}, ""},
		{"ended yesterday", query.LeadAccountView{Mode: "complimentary", EndsOn: day(2026, 12, 16)}, "entitlement_ended"},
		{"ended beats exhausted", query.LeadAccountView{Mode: "complimentary", AllowanceTotal: ip(1), AllowanceUsed: 1, EndsOn: day(2026, 12, 16)}, "entitlement_ended"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.v.Block(today); got != tc.want {
				t.Fatalf("Block = %q, want %q", got, tc.want)
			}
		})
	}
	// an IST day roll: the cap counted yesterday does not block today
	late := time.Date(2026, 12, 17, 18, 40, 0, 0, time.UTC) // 00:10 IST on the 18th
	if got := (query.LeadAccountView{Mode: "complimentary", DailyCap: ip(1), UsedToday: 0}).Block(leadaccount.BusinessDay(late)); got != "" {
		t.Fatalf("a new IST day has a fresh cap, Block = %q", got)
	}
}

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
