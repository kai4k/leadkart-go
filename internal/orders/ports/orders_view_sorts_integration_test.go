//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// The Orders lists' views and sorts over HTTP (ADR 0089), and the cheque register's filters.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// ordersViews are every `view=` value of each Orders list that has views; "" is the list without one.
var ordersViews = map[string][]string{
	"GET /api/v1/orders/cheques": {"", "to_deposit", "post_dated", "stale", "in_clearing", "bounced", "cleared", "returned", "settled"},
}

func TestHTTP_Orders_ViewSorts(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	seen := 0
	for _, spec := range ordersports.ListSpecs() {
		views, ok := ordersViews[spec.Route]
		if !ok {
			if len(spec.ViewSorts) > 0 {
				t.Errorf("%s declares view sorts and is not exercised here", spec.Route)
			}
			continue
		}
		seen++
		for view := range spec.ViewSorts {
			if !slices.Contains(views, view) {
				t.Errorf("%s: view %q is not exercised here", spec.Route, view)
			}
		}
		path := strings.TrimPrefix(spec.Route, "GET ")
		for _, view := range views {
			offered, narrowed := spec.ViewSorts[view]
			for _, opt := range spec.Sorts {
				sort := opt.Sort.String()
				r := w.F.AuthedJSON(t, http.MethodGet, path+"?view="+view+"&sort="+sort, w.Owner.AccessToken, nil)
				if narrowed && !slices.Contains(offered, sort) {
					if r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != listquery.CodeSortNotOffered {
						t.Errorf("%s view=%q sort=%s: %d %s, want sort_not_offered", path, view, sort, r.Status, r.Body)
					}
					continue
				}
				var page struct {
					Sort string `json:"sort"`
				}
				if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil || page.Sort != sort {
					t.Errorf("%s view=%q sort=%s: %d %s", path, view, sort, r.Status, r.Body)
				}
			}
			r := w.F.AuthedJSON(t, http.MethodGet, path+"?view="+view+"&sort=nope:asc", w.Owner.AccessToken, nil)
			if r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != listquery.CodeInvalidSort {
				t.Errorf("%s view=%q: an unknown sort answered %d %s", path, view, r.Status, r.Body)
			}
		}
	}
	if seen != len(ordersViews) {
		t.Errorf("%d of %d lists with views are registered", seen, len(ordersViews))
	}
}

func TestHTTP_Cheques_FiltersAndSorts(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	day := func(ago int) string { return time.Now().UTC().AddDate(0, 0, -ago).Format(time.DateOnly) }
	record := func(number, bank string, amount int64, ago int) string {
		t.Helper()
		r := w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", w.Owner.AccessToken, ordersports.RecordChequeRequest{
			CustomerLeadID: w.Customer, Number: number, DraweeBank: bank, DrawerName: "Sharma Medicos",
			AmountPaise: amount, ChequeDate: day(ago), ReceivedOn: day(ago),
		})
		var c ordersports.ChequeDto
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("log cheque %s: %d %s", number, r.Status, r.Body)
		}
		return c.ID
	}
	old := record("000321", "HDFC Bank", 300000, 20)
	mid := record("000399", "State Bank of India", 100000, 10)
	young := record("004521", "HDFC Bank", 200000, 1)

	read := func(qs string) ([]string, string) {
		t.Helper()
		r := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/cheques"+qs, w.Owner.AccessToken, nil)
		var page ordersports.ListChequesResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
			t.Fatalf("%s: %d %s", qs, r.Status, r.Body)
		}
		got := []string{}
		for _, c := range page.Items {
			got = append(got, c.ID)
		}
		return got, page.Sort
	}
	want := func(qs string, ids ...string) {
		t.Helper()
		if got, _ := read(qs); !slices.Equal(got, ids) {
			t.Errorf("%s: %v, want %v", qs, got, ids)
		}
	}

	if _, sort := read(""); sort != "cheque_date:asc" {
		t.Errorf("default sort %q", sort)
	}
	if _, sort := read("?view=cleared"); sort != "cheque_date:desc" {
		t.Errorf("default sort of a history view %q", sort)
	}
	want("?sort=cheque_date:asc", old, mid, young)
	want("?sort=cheque_date:desc", young, mid, old)
	want("?sort=amount:desc", old, young, mid)
	want("?bank=hdfc", old, young)
	want("?number=0003", old, mid)
	want("?amount_min=200000", old, young)
	want("?amount_max=199999", mid)
	want("?cheque_from="+day(12)+"&cheque_to="+day(5), mid)
}
