//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* bounds container startup; requests use t.Context().

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// The Payments > Customers list over HTTP (ADR 0089): a phone prefix and a GSTIN find the customer through its lead,
// and the account filters narrow the same list.
func TestE2E_Customers_Filters(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tok := f.registerAndLogin(t, "custfilters").AccessToken
	lead := func(name, phone, gstin string) string {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", tok,
			crmports.CreateLeadRequest{ContactName: name, PhoneE164: phone, GSTIN: gstin, City: "Pune", Pincode: "411001"})
		var out crmports.CreateLeadResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("create lead %s: %d %s", name, r.status, r.body)
		}
		return out.ID
	}
	sharma := lead("Sharma Medical", "+919876543210", "27AAPFU0939F1ZV")
	verma := lead("Verma Chemists", "+919123456780", "")
	for id, hold := range map[string]string{sharma: "on", verma: "auto"} {
		req := ordersports.SetCustomerAccountRequest{Hold: hold, Reason: "agreed"}
		if hold == "on" {
			req.HoldReason = "audit"
		}
		if r := f.authedJSON(t, http.MethodPut, "/api/v1/orders/customer-accounts/"+id, tok, req); r.status != http.StatusOK {
			t.Fatalf("set account: %d %s", r.status, r.body)
		}
	}

	read := func(qs string) []string {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/customer-accounts"+qs, tok, nil)
		var l ordersports.ListCustomerAccountsResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &l) != nil || l.Sort != "oldest_due:asc" {
			t.Fatalf("list customers %q: %d %s", qs, r.status, r.body)
		}
		ids := []string{}
		for _, v := range l.Items {
			ids = append(ids, v.CustomerLeadID)
		}
		return ids
	}
	if got := read(""); len(got) != 2 {
		t.Fatalf("unfiltered = %v", got)
	}
	for qs, want := range map[string]string{
		"?phone=98765":           sharma,
		"?phone=%2B919123456780": verma,
		"?gstin=27aapfu0939f1zv": sharma,
		"?customer=ver":          verma,
		"?hold=on":               sharma,
	} {
		if got := read(qs); len(got) != 1 || got[0] != want {
			t.Errorf("%s = %v, want only %s", qs, got, want)
		}
	}
	for _, qs := range []string{"?phone=55555", "?has_overdue=true", "?over_limit=true", "?hold=off"} {
		if got := read(qs); len(got) != 0 {
			t.Errorf("%s = %v, want none", qs, got)
		}
	}
}
