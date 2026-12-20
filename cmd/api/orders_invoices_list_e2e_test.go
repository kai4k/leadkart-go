//go:build integration

// arch-test:no-timeout-needed — test bounded by the go test binary timeout.

package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// The invoices list (design 1.12): one row per issued invoice, filtered by status, number, customer and issue date, and
// the single read by id behind a row. An own-scope rep sees neither another rep's row nor its document.
func TestE2E_InvoicesList(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "invlist")
	ordersInvoicedOrder(t, f, owner.AccessToken)
	ordersInvoicedOrder(t, f, owner.AccessToken)

	const base = "/api/v1/orders/invoices"
	read := func(tok, qs string) ordersports.ListInvoicesResponse {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, base+qs, tok, nil)
		var out ordersports.ListInvoicesResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("list %q: %d %s", qs, r.status, r.body)
		}
		return out
	}

	all := read(owner.AccessToken, "")
	if len(all.Items) != 2 || all.HasMore || all.Sort != "issued_at:desc" {
		t.Fatalf("list: %+v", all)
	}
	newest, oldest := all.Items[0], all.Items[1]
	if newest.IssuedAt.Before(oldest.IssuedAt) {
		t.Fatalf("newest first: %v then %v", newest.IssuedAt, oldest.IssuedAt)
	}
	if newest.ID == "" || newest.NumberDisplay == "" || newest.OrderID == "" || newest.CustomerLeadID == "" ||
		newest.CustomerName == "" || newest.DueOn == "" || newest.Status != "open" ||
		newest.GrandTotalPaise <= 0 || newest.OutstandingPaise <= 0 || newest.OutstandingPaise > newest.GrandTotalPaise {
		t.Fatalf("row: %+v", newest)
	}

	// The row owes what the receivables read says it owes: the fixture order took an advance.
	rcv := f.authedJSON(t, http.MethodGet, "/api/v1/orders/receivables", owner.AccessToken, nil)
	var owed ordersports.ListReceivablesResponse
	if rcv.status != http.StatusOK || json.Unmarshal(rcv.body, &owed) != nil || len(owed.Items) != 2 {
		t.Fatalf("receivables: %d %s", rcv.status, rcv.body)
	}
	for _, o := range owed.Items {
		for _, row := range all.Items {
			if o.InvoiceID != nil && *o.InvoiceID == row.ID && o.OutstandingPaise != row.OutstandingPaise {
				t.Errorf("invoice %s: list owes %d, receivables %d", row.ID, row.OutstandingPaise, o.OutstandingPaise)
			}
		}
	}

	day := func(add int) string { return newest.IssuedAt.AddDate(0, 0, add).Format(time.DateOnly) }
	for qs, want := range map[string]int{
		"?status=open":      2,
		"?status=overdue":   0,
		"?status=paid":      0,
		"?status=cancelled": 0,
		"?number=" + url.QueryEscape(newest.NumberDisplay): 1,
		"?number=999999": 0,
		"?customer=" + url.QueryEscape(newest.CustomerName):            -1,
		"?customer=nobody+at+all":                                      0,
		"?customer_lead_id=" + newest.CustomerLeadID:                   -1,
		"?customer_lead_id=" + uuid.NewString():                        0,
		"?issued_from=" + day(-2) + "&issued_to=" + day(1):             2,
		"?issued_from=" + day(2):                                       0,
		"?status=open&number=" + url.QueryEscape(newest.NumberDisplay): 1,
		"?status=paid&customer_lead_id=" + newest.CustomerLeadID:       0,
	} {
		got := len(read(owner.AccessToken, qs).Items)
		if want == -1 && got == 0 || want >= 0 && got != want {
			t.Errorf("%s: %d rows, want %d", qs, got, want)
		}
	}
	for qs, code := range map[string]string{
		"?sort=total:desc":                      "invalid_sort",
		"?status=draft":                         "invalid_filter",
		"?issued_from=yesterday":                "invalid_issued_from",
		"?customer=ab":                          "customer_query_too_short",
		"?customer=abc&number=1":                "invalid_filter",
		"?customer_lead_id=nope":                "invalid_customer_lead_id",
		"?sort=issued_at:desc&cursor=not-a-one": "invalid_cursor",
	} {
		r := f.authedJSON(t, http.MethodGet, base+qs, owner.AccessToken, nil)
		if r.status != http.StatusBadRequest || errorCode(t, r.body) != code {
			t.Errorf("%s: %d %s, want 400 %s", qs, r.status, r.body, code)
		}
	}

	// One row a page, both directions: the second page continues where the first stopped.
	for dir, want := range map[string][]string{"desc": {newest.ID, oldest.ID}, "asc": {oldest.ID, newest.ID}} {
		qs := "?page_size=1&sort=issued_at:" + dir
		p1 := read(owner.AccessToken, qs)
		if len(p1.Items) != 1 || !p1.HasMore || p1.NextCursor == "" || p1.Items[0].ID != want[0] {
			t.Fatalf("%s page 1: %+v", dir, p1)
		}
		p2 := read(owner.AccessToken, qs+"&cursor="+url.QueryEscape(p1.NextCursor))
		if len(p2.Items) != 1 || p2.HasMore || p2.Items[0].ID != want[1] {
			t.Fatalf("%s page 2: %+v", dir, p2)
		}
	}

	one := f.authedJSON(t, http.MethodGet, base+"/"+newest.ID, owner.AccessToken, nil)
	var doc struct {
		ID string `json:"id"`
	}
	if one.status != http.StatusOK || json.Unmarshal(one.body, &doc) != nil || doc.ID != newest.ID {
		t.Fatalf("read one: %d %s", one.status, one.body)
	}
	if r := f.authedJSON(t, http.MethodGet, base+"/"+uuid.NewString(), owner.AccessToken, nil); r.status != http.StatusNotFound || errorCode(t, r.body) != "invoice_not_found" {
		t.Errorf("unknown invoice: %d %s", r.status, r.body)
	}

	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.loginToken(t, rep.email, rep.password)
	if got := read(repTok, ""); len(got.Items) != 0 {
		t.Errorf("rep lists another rep's invoices: %+v", got.Items)
	}
	if r := f.authedJSON(t, http.MethodGet, base+"/"+newest.ID, repTok, nil); r.status != http.StatusNotFound || errorCode(t, r.body) != "invoice_not_found" {
		t.Errorf("rep reads another rep's invoice: %d %s", r.status, r.body)
	}
}
