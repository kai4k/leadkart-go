//go:build integration

// arch-test:no-timeout-needed — newHTTP*Fixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// The approvals boxes over real HTTP and Postgres (ADR 0089): longest waiting first, both directions paged,
// requester and asked-on filters.
func TestHTTP_Approvals_ListFiltersAndSorts(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	ask := func(bps int32) string {
		r := w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+w.Quote(t, bps)+"/discount-approvals", w.RepTok,
			ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
		var created ordersports.CreatedIDResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
			t.Fatalf("ask: %d %s", r.Status, r.Body)
		}
		return created.ID
	}
	first, second := ask(600), ask(700)

	get := func(tok, query string) ([]string, ordersports.ListApprovalsResponse) {
		r := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/approvals?"+query, tok, nil)
		var page ordersports.ListApprovalsResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
			t.Fatalf("list %q: %d %s", query, r.Status, r.Body)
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
	for _, box := range []struct{ tok, query string }{{w.LeadTok, "box=to_decide&kind=discount"}, {w.RepTok, "box=mine"}} {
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
		want(box.tok, box.query+"&requester="+w.Rep.MembershipID, first, second)
		want(box.tok, box.query+"&requester="+w.Lead.MembershipID)
	}

	_, page := get(w.LeadTok, "box=to_decide&kind=discount&page_size=1")
	for query, code := range map[string]string{
		"sort=created:desc&cursor=" + page.NextCursor: "invalid_cursor",
		"sort=value:asc":        "invalid_sort",
		"requester=someone":     "invalid_filter",
		"created_from=1st+July": "invalid_created_from",
	} {
		r := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=to_decide&kind=discount&"+query, w.LeadTok, nil)
		hosttest.WantCode(t, query, r, http.StatusBadRequest, code)
	}
}
