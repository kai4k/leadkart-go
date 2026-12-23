//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// The lead list's shared grammar end to end on the wired stack: filters, owners, sorts and the cursor
// that belongs to the sort that issued it.

package ports_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

type leadListPage struct {
	Items []struct {
		ContactName string `json:"contact_name"`
	} `json:"items"`
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor"`
	Sort       string `json:"sort"`
}

func TestHTTP_LeadList_FiltersSortsAndCursorKey(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "leadlist")
	tok := owner.AccessToken
	for _, l := range []crmports.CreateLeadRequest{
		{ContactName: "Chetan", PhoneE164: "+919800000003", City: "Pune", Pincode: "411001", BusinessType: "PCD"},
		{ContactName: "Anil", PhoneE164: "+919800000001", City: "Pune", Pincode: "411001", BusinessType: "PCD"},
		{ContactName: "Bina", PhoneE164: "+919800000002", City: "Delhi", Pincode: "110001", BusinessType: "PCD"},
	} {
		if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", tok, l); r.Status != http.StatusCreated {
			t.Fatalf("create %s: %d %s", l.ContactName, r.Status, r.Body)
		}
	}
	list := func(query string) (int, leadListPage, string) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads"+query, tok, nil)
		var page leadListPage
		if err := json.Unmarshal(r.Body, &page); err != nil {
			t.Fatalf("list%s: %v %s", query, err, r.Body)
		}
		return r.Status, page, string(r.Body)
	}
	names := func(query string) []string {
		t.Helper()
		st, page, body := list(query)
		if st != http.StatusOK {
			t.Fatalf("list%s: %d %s", query, st, body)
		}
		out := []string{}
		for _, it := range page.Items {
			out = append(out, it.ContactName)
		}
		return out
	}

	if got := names("?city=pune&sort=name:asc"); !slices.Equal(got, []string{"Anil", "Chetan"}) {
		t.Errorf("city=pune sorted by name = %v, want Anil, Chetan", got)
	}
	if got := names("?phone=9800000002"); !slices.Equal(got, []string{"Bina"}) {
		t.Errorf("phone search = %v, want Bina", got)
	}

	// a name:asc cursor is that sort's alone
	st, first, body := list("?sort=name:asc&page_size=1")
	if st != http.StatusOK || !first.HasMore || first.Sort != "name:asc" || first.NextCursor == "" {
		t.Fatalf("first page: %d %s", st, body)
	}
	if got := names("?sort=name:asc&page_size=2&cursor=" + url.QueryEscape(first.NextCursor)); !slices.Equal(got, []string{"Bina", "Chetan"}) {
		t.Errorf("second page by name = %v, want Bina, Chetan", got)
	}
	for _, tc := range []struct{ query, code string }{
		{"?sort=created:desc&cursor=" + url.QueryEscape(first.NextCursor), "invalid_cursor"},
		{"?owner=none&sort=name:asc", "sort_not_offered"},
		{"?sort=city:asc", "invalid_sort"},
		{"?assignee=" + owner.MembershipID, "invalid_filter"},
		{"?unassigned=true", "invalid_filter"},
		{"?name=a&phone=98000", "invalid_filter"},
	} {
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads"+tc.query, tok, nil)
		var e struct {
			Error string `json:"error"`
		}
		if r.Status != http.StatusBadRequest || json.Unmarshal(r.Body, &e) != nil || e.Error != tc.code {
			t.Errorf("%s: %d %s, want 400 %s", tc.query, r.Status, r.Body, tc.code)
		}
	}
}
