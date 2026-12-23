package ports

import (
	"bytes"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"io"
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

// RG2-M16: order_id selects the single-note answer, so list parameters beside it are a client mistake
// made visible (400 invalid_filter), never silently dropped. An empty app.Application proves nothing runs.
func TestByOrder_RefusesListParameters(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	const tenantID = "0190a000-0000-7000-8000-00000000000a"
	const orderID = "0190a000-0000-7000-8000-0000000000ab"
	for _, extra := range []string{"status=pending", "cursor=abc", "page_size=10", "status="} {
		t.Run(extra, func(t *testing.T) {
			t.Parallel()
			c := &jwt.Claims{TenantID: tenantID, MembershipID: "0190a000-0000-7000-8000-0000000000cc"}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?order_id="+orderID+"&"+extra, http.NoBody)
			r = r.WithContext(tenancy.WithID(authn.WithClaims(r.Context(), c), tenancy.ID(tenantID)))
			rec := httptest.NewRecorder()
			handleGetByOrder(log, app.Application{}).ServeHTTP(rec, r)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errCodeInvalidFilter) {
				t.Fatalf("%s: %d %s, want 400 %s", extra, rec.Code, rec.Body.String(), errCodeInvalidFilter)
			}
		})
	}
}

// order_id (body and query) goes through authn.CanonicalID like every other id:
// whitespace and the nil UUID are rejected, never trimmed or accepted. An empty
// app.Application proves the request is refused before any command runs.
func TestOrderID_RejectsWhitespaceAndNilUUID(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	const tenantID = "0190a000-0000-7000-8000-00000000000a"
	const orderID = "0190a000-0000-7000-8000-0000000000ab"
	ctx := func(r *http.Request) *http.Request {
		c := &jwt.Claims{TenantID: tenantID, MembershipID: "0190a000-0000-7000-8000-0000000000cc"}
		return r.WithContext(tenancy.WithID(authn.WithClaims(r.Context(), c), tenancy.ID(tenantID)))
	}
	for name, bad := range map[string]string{
		"leading space":  " " + orderID,
		"trailing space": orderID + " ",
		"nil uuid":       "00000000-0000-0000-0000-000000000000",
	} {
		t.Run("body "+name, func(t *testing.T) {
			t.Parallel()
			body := `{"order_id":"` + bad + `","carrier_name":"c","box_count":1,"weight_grams":1}`
			r := ctx(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", bytes.NewBufferString(body)))
			rec := httptest.NewRecorder()
			handleCreate(log, app.Application{}).ServeHTTP(rec, r)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errCodeInvalidOrderID) {
				t.Fatalf("%q: %d %s, want 400 %s", bad, rec.Code, rec.Body.String(), errCodeInvalidOrderID)
			}
		})
		t.Run("query "+name, func(t *testing.T) {
			t.Parallel()
			r := ctx(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?order_id="+strings.ReplaceAll(bad, " ", "%20"), http.NoBody))
			rec := httptest.NewRecorder()
			handleGetByOrder(log, app.Application{}).ServeHTTP(rec, r)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errCodeInvalidOrderID) {
				t.Fatalf("%q: %d %s, want 400 %s", bad, rec.Code, rec.Body.String(), errCodeInvalidOrderID)
			}
		})
	}
}
