//go:build integration

// arch-test:no-timeout-needed — newE2E*Fixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// The approvals boxes over real HTTP and Postgres (ADR 0089): longest waiting first, both directions paged,
// requester and asked-on filters.
func TestE2E_Approvals_ListFiltersAndSorts(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	ask := func(bps int32) string {
		r := w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+w.quote(t, bps)+"/discount-approvals", w.repTok,
			ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
		var created ordersports.CreatedIDResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
			t.Fatalf("ask: %d %s", r.status, r.body)
		}
		return created.ID
	}
	first, second := ask(600), ask(700)

	get := func(tok, query string) ([]string, ordersports.ListApprovalsResponse) {
		r := w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/approvals?"+query, tok, nil)
		var page ordersports.ListApprovalsResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil {
			t.Fatalf("list %q: %d %s", query, r.status, r.body)
		}
		ids := make([]string, 0, len(page.Items))
		for _, it := range page.Items {
			ids = append(ids, it.ID)
		}
		return ids, page
	}
	want := func(tok, query string, ids ...string) ordersports.ListApprovalsResponse {
		got, page := get(tok, query)
		if !slices.Equal(got, ids) {
			t.Fatalf("list %q: %v, want %v", query, got, ids)
		}
		return page
	}

	// The business day is the company's (IST by default).
	day := func(offset int) string {
		return time.Now().UTC().Add(330*time.Minute).AddDate(0, 0, offset).Format(time.DateOnly)
	}
	for _, box := range []struct{ tok, query string }{{w.leadTok, "box=to_decide&kind=discount"}, {w.repTok, "box=mine"}} {
		if page := want(box.tok, box.query, first, second); page.Sort != "created:asc" {
			t.Fatalf("default sort %q", page.Sort)
		}
		for _, s := range []struct {
			sort, one, two string
		}{{"created:asc", first, second}, {"created:desc", second, first}} {
			q := box.query + "&page_size=1&sort=" + s.sort
			page := want(box.tok, q, s.one)
			want(box.tok, q+"&cursor="+page.NextCursor, s.two)
		}
		want(box.tok, box.query+"&created_from="+day(0)+"&created_to="+day(0), first, second)
		want(box.tok, box.query+"&created_from="+day(1))
		want(box.tok, box.query+"&created_to="+day(-1))
		want(box.tok, box.query+"&sort=created:desc&created_from="+day(1))
		want(box.tok, box.query+"&requester="+w.rep.membershipID, first, second)
		want(box.tok, box.query+"&requester="+w.lead.membershipID)
	}

	_, page := get(w.leadTok, "box=to_decide&kind=discount&page_size=1")
	for query, code := range map[string]string{
		"sort=created:desc&cursor=" + page.NextCursor: "invalid_cursor",
		"sort=value:asc":        "invalid_sort",
		"requester=someone":     "invalid_filter",
		"created_from=1st+July": "invalid_created_from",
	} {
		r := w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=to_decide&kind=discount&"+query, w.leadTok, nil)
		wantCode(t, query, r, http.StatusBadRequest, code)
	}
}
