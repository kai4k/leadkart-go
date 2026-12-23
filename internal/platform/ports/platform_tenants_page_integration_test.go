//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// C3-3 end to end: the operator's companies list as a keyset page with a status filter, a name search and
// the status counts, and the refusals a bad filter gets.

package ports_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_PlatformTenants_PageFilterSearchAndCounts(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "pageacme")
	b := f.RegisterAndLogin(t, "pageglobex")
	c := f.RegisterAndLogin(t, "pageinitech")
	platformTok := f.MintPlatformToken(t, "")

	list := func(query string) (int, ports.ListAllTenantsResponse, []byte) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/tenants"+query, platformTok, nil)
		var out ports.ListAllTenantsResponse
		if r.Status == http.StatusOK {
			if err := json.Unmarshal(r.Body, &out); err != nil {
				t.Fatalf("list body: %v %s", err, r.Body)
			}
		}
		return r.Status, out, r.Body
	}
	ids := func(l ports.ListAllTenantsResponse) []string {
		out := []string{}
		for _, tn := range l.Tenants {
			out = append(out, tn.ID)
		}
		return out
	}

	st, firstPage, body := list("?page_size=2")
	if st != http.StatusOK || !firstPage.HasMore || firstPage.NextCursor == "" || firstPage.StatusCounts == nil {
		t.Fatalf("first page: %d %s, want has_more, a cursor and the status counts", st, body)
	}
	if firstPage.StatusCounts.Active < 3 {
		t.Errorf("status_counts.active = %d, want at least the three registered companies", firstPage.StatusCounts.Active)
	}
	st, second, body := list("?page_size=2&cursor=" + url.QueryEscape(firstPage.NextCursor))
	if st != http.StatusOK || second.StatusCounts != nil {
		t.Fatalf("second page: %d %s, want 200 without counts", st, body)
	}
	seen := map[string]bool{}
	for _, id := range append(ids(firstPage), ids(second)...) {
		if seen[id] {
			t.Errorf("company %s is on two pages", id)
		}
		seen[id] = true
	}

	if st, got, body := list("?q=" + url.QueryEscape(b.Slug)); st != http.StatusOK || len(got.Tenants) != 1 || got.Tenants[0].ID != b.TenantID {
		t.Errorf("q=%s: %d %s, want exactly that company", b.Slug, st, body)
	}
	if st, got, _ := list("?status=active&page_size=200"); st != http.StatusOK || !hosttest.ContainsID(ids(got), a.TenantID) || !hosttest.ContainsID(ids(got), c.TenantID) {
		t.Errorf("status=active: %d, want the active companies", st)
	}
	if st, got, _ := list("?status=suspended"); st != http.StatusOK || hosttest.ContainsID(ids(got), a.TenantID) {
		t.Errorf("status=suspended listed an active company (%d)", st)
	}
	for q, code := range map[string]string{"?status=deleted": "invalid_status_filter", "?cursor=!!": "invalid_cursor", "?q=a": "search_query_too_short"} {
		if st, _, body := list(q); st != http.StatusBadRequest || !hosttest.JsonHasError(body, code) {
			t.Errorf("%s: %d %s, want 400 %s", q, st, body, code)
		}
	}
}
