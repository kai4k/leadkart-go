package ports

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestParseConsignmentList_W3(t *testing.T) {
	t.Parallel()
	parse := func(raw string) (noteListParams, *httptest.ResponseRecorder, bool) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/dispatch/consignment-notes?"+raw, http.NoBody)
		p, ok := parseNoteList(rec, slog.New(slog.DiscardHandler), r, "0198d3a4-0000-7000-8000-000000000001")
		return p, rec, ok
	}

	p, rec, ok := parse("status=pending&status=dispatched&carrier=BlueDart&failure_reason=order_stock_expired" +
		"&created_from=2026-12-01&created_to=2026-12-02&dispatched_from=2026-12-03&docket=%20DK12%20&customer=Med" +
		"&owner=0198D3A4-0000-7000-8000-000000000002")
	if !ok {
		t.Fatalf("refused: %s", rec.Body)
	}
	q := p.query
	if !slices.Equal(q.Statuses, []string{"pending", "dispatched"}) || !slices.Equal(q.Carriers, []string{"BlueDart"}) ||
		!slices.Equal(q.FailureReasons, []string{"order_stock_expired"}) || q.Docket != "DK12" || q.Customer != "Med" {
		t.Fatalf("filters = %+v", q)
	}
	if q.Created.From == nil || q.Created.To == nil || q.Dispatched.From == nil || q.Dispatched.To != nil {
		t.Fatalf("ranges = %+v %+v", q.Created, q.Dispatched)
	}
	if !slices.Equal(q.Owners.Owners, []string{"0198d3a4-0000-7000-8000-000000000002"}) || p.sort != "created:desc" {
		t.Fatalf("owners = %v, sort = %q", q.Owners.Owners, p.sort)
	}

	for _, sort := range []string{"dispatched:desc", "expected_delivery:asc", "created:desc"} {
		if p, rec, ok := parse("sort=" + sort); !ok || p.sort != sort || p.query.Sort.String() != sort {
			t.Errorf("sort %s: ok=%v sort=%q body=%s", sort, ok, p.sort, rec.Body)
		}
	}

	for raw, code := range map[string]string{
		"status=lost":                          errCodeInvalidStatusFilter,
		"sort=docket:asc":                      "invalid_sort",
		"sort=dispatched:asc":                  "invalid_sort",
		"sort=expected_delivery:desc":          "invalid_sort",
		"owner=none":                           errCodeInvalidFilter,
		"docket=ab":                            "search_query_too_short",
		"customer=ab":                          "customer_query_too_short",
		"customer=" + strings.Repeat("a", 101): "customer_query_too_long",
		"created_from=1-1-2026":                "invalid_created_from",
		"dispatched_from=2026-12-02&dispatched_to=2026-12-01": "invalid_dispatched_range",
		"carrier=" + strings.Repeat("a", 201):                 errCodeInvalidFilter,
	} {
		_, rec, ok := parse(raw)
		if ok || rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"`+code+`"`) {
			t.Errorf("%s: ok=%v status=%d body=%s, want 400 %s", raw, ok, rec.Code, rec.Body, code)
		}
	}
}
