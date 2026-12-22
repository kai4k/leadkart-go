//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// GET /api/v1/orders/orders in the shared list grammar (ADR 0089): the sorts, the owner and team, amount, invoiced,
// dispatched and number filters.

package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// order approves a fresh quotation of the rep's customer, undiscounted, and returns its order id.
func (w approvalsWorld) order(t *testing.T, quantity int32) string {
	t.Helper()
	r := w.f.authedJSON(t, http.MethodPost, w.quotes, w.repTok, ordersports.CreateQuotationRequest{
		CustomerLeadID: w.customer, Items: []ordersports.QuotationLineRequest{{ProductID: w.product, Quantity: quantity}},
	})
	var c ordersports.CreateQuotationResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
		t.Fatalf("create quotation: %d %s", r.status, r.body)
	}
	r = w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+c.QuotationID+"/approve", w.owner.AccessToken, nil)
	var ap ordersports.ApproveQuotationResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &ap) != nil {
		t.Fatalf("approve: %d %s", r.status, r.body)
	}
	return ap.OrderID
}

func TestE2E_Orders_FiltersSortsAndOwner(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	f, owner := w.f, w.owner.AccessToken
	// oldest first: the dearest, the cheapest, the middle one
	var ids []string
	for _, quantity := range []int32{5, 1, 3} {
		ids = append(ids, w.order(t, quantity))
		time.Sleep(5 * time.Millisecond) // arch-test:wait-justified — created_at must differ between rows; the order of the list is the assertion
	}
	dear, cheap, middle := ids[0], ids[1], ids[2]
	read := func(tok, qs string) ([]string, ordersports.ListOrdersResponse) {
		t.Helper()
		st, page, body := listOrders(t, f, tok, qs, nil)
		if st != http.StatusOK {
			t.Fatalf("%s: %d %s", qs, st, body)
		}
		got := []string{}
		for _, o := range page.Items {
			got = append(got, o.ID)
		}
		return got, page
	}
	want := func(qs string, ids ...string) {
		t.Helper()
		if got, _ := read(owner, qs); !slices.Equal(got, ids) {
			t.Errorf("%s: %v, want %v", qs, got, ids)
		}
	}

	for sort, ids := range map[string][]string{
		"placed:desc": {middle, cheap, dear}, "placed:asc": {dear, cheap, middle},
		"amount:desc": {dear, middle, cheap}, "amount:asc": {cheap, middle, dear},
	} {
		got, page := read(owner, "?sort="+sort)
		if !slices.Equal(got, ids) || page.Sort != sort {
			t.Errorf("sort=%s: %v (answers %q), want %v", sort, got, page.Sort, ids)
		}
		first, p1 := read(owner, "?page_size=2&sort="+sort)
		rest, _ := read(owner, "?page_size=2&sort="+sort+"&cursor="+url.QueryEscape(p1.NextCursor))
		if paged := slices.Concat(first, rest); !slices.Equal(paged, ids) {
			t.Errorf("sort=%s paged: %v, want %v", sort, paged, ids)
		}
	}

	_, all := read(owner, "?sort=amount:asc")
	cheapest, mid := all.Items[0], all.Items[1]
	want("?amount_min="+strconv.FormatInt(mid.GrandTotalPaise, 10), middle, dear)
	want("?amount_max="+strconv.FormatInt(cheapest.GrandTotalPaise, 10), cheap)
	want("?number="+url.QueryEscape(mid.NumberDisplay), middle)
	want("?status=quotation_approved&status=confirmed", middle, cheap, dear)
	want("?invoiced=true")
	want("?dispatched=true")
	want("?owner="+w.rep.membershipID, middle, cheap, dear)
	want("?team="+w.lead.membershipID, middle, cheap, dear)

	// an owner or a team outside the caller's own scope is an empty page, never a refusal
	for _, qs := range []string{"?owner=" + w.rep.membershipID, "?team=" + w.lead.membershipID} {
		if got, _ := read(w.otherTok, qs); len(got) != 0 {
			t.Errorf("another team lead, %s: %v, want none", qs, got)
		}
	}
}
