//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// GET /api/v1/orders/quotations in the shared list grammar (ADR 0089): the sorts, the owner and team, amount,
// needs-approval and number filters.

package ports_test

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestHTTP_Quotations_FiltersAndSorts(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	f, owner := w.F, w.Owner.AccessToken
	// oldest first: the dearest, the cheapest (8% off, so it waits for its approval), the middle one
	var ids []string
	for _, discount := range []int32{0, 800, 400} {
		ids = append(ids, w.Quote(t, discount))
		time.Sleep(5 * time.Millisecond) // arch-test:wait-justified — created_at must differ between rows; the order of the list is the assertion
	}
	dear, cheap, middle := ids[0], ids[1], ids[2]
	if r := f.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+cheap+"/discount-approvals", w.RepTok, ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"}); r.Status != http.StatusCreated {
		t.Fatalf("ask for the discount: %d %s", r.Status, r.Body)
	}
	read := func(qs string) ([]string, ordersports.ListQuotationsResponse) {
		t.Helper()
		st, page, body := hosttest.ListQuotations(t, f, owner, qs, nil)
		if st != http.StatusOK {
			t.Fatalf("%s: %d %s", qs, st, body)
		}
		got := []string{}
		for _, q := range page.Items {
			got = append(got, q.ID)
		}
		return got, page
	}
	want := func(qs string, ids ...string) {
		t.Helper()
		if got, _ := read(qs); !slices.Equal(got, ids) {
			t.Errorf("%s: %v, want %v", qs, got, ids)
		}
	}

	for sort, ids := range map[string][]string{
		"placed:desc": {middle, cheap, dear}, "placed:asc": {dear, cheap, middle},
		"amount:desc": {dear, middle, cheap}, "amount:asc": {cheap, middle, dear},
	} {
		got, page := read("?sort=" + sort)
		if !slices.Equal(got, ids) || page.Sort != sort {
			t.Errorf("sort=%s: %v (answers %q), want %v", sort, got, page.Sort, ids)
		}
		// the same order two rows at a time
		first, p1 := read("?page_size=2&sort=" + sort)
		rest, _ := read("?page_size=2&sort=" + sort + "&cursor=" + url.QueryEscape(p1.NextCursor))
		if paged := slices.Concat(first, rest); !slices.Equal(paged, ids) {
			t.Errorf("sort=%s paged: %v, want %v", sort, paged, ids)
		}
	}
	if _, page := read(""); page.Sort != "placed:desc" {
		t.Errorf("default sort %q", page.Sort)
	}

	_, all := read("?sort=amount:asc")
	cheapest, mid := all.Items[0], all.Items[1]
	want("?needs_approval=true", cheap)
	want("?amount_min="+strconv.FormatInt(mid.GrandTotalPaise, 10), middle, dear)
	want("?amount_max="+strconv.FormatInt(cheapest.GrandTotalPaise, 10), cheap)
	want("?number="+url.QueryEscape(mid.NumberDisplay), middle)
	want("?status=draft&status=approved", middle, cheap, dear)
	want("?status=approved")
	want("?owner="+w.Rep.MembershipID, middle, cheap, dear)
	want("?team="+w.Lead.MembershipID, middle, cheap, dear)
	want("?owner=" + w.F.CreateMember(t, w.Owner, "stranger").MembershipID)

	_, p1 := read("?page_size=2&sort=amount:asc")
	for qs, code := range map[string]string{
		"?sort=state:asc": "invalid_sort",
		"?owner=none":     "invalid_filter",
		"?number=abc":     "invalid_filter",
		"?amount_min=x":   "invalid_amount_min",
		// a cursor belongs to the sort that minted it
		"?sort=placed:asc&cursor=" + url.QueryEscape(p1.NextCursor): "invalid_cursor",
	} {
		st, _, body := hosttest.ListQuotations(t, f, owner, qs, nil)
		if st != http.StatusBadRequest || hosttest.DecodeErrorCode(t, body) != code {
			t.Errorf("%s: %d %s, want 400 %s", qs, st, body, code)
		}
	}
}
