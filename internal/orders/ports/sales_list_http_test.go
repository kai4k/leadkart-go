package ports

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// capturingQuotations records the filter the quotation list was read with.
type capturingQuotations struct{ got *query.QuotationListFilter }

// CountQuotations satisfies the reader; no test here counts.
func (capturingQuotations) CountQuotations(context.Context, tenancy.ID, query.QuotationListFilter, int) (int, error) {
	return 0, nil
}

func (c capturingQuotations) ListQuotations(_ context.Context, _ tenancy.ID, f query.QuotationListFilter, _ pagination.Cursor, _ int) ([]query.QuotationView, error) {
	*c.got = f
	return nil, nil
}

type listAnswer struct {
	Error string `json:"error"`
	Sort  string `json:"sort"`
}

func listCall(t *testing.T, a app.Application, tid tenancy.ID, target string) (int, listAnswer) {
	t.Helper()
	q := permission.IdentityPermissions.Orders.Quotations
	rec := routedAs(t, a, tid, []string{q.Read, q.ReadAll}, http.MethodGet, target, "")
	var body listAnswer
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return rec.Code, body
}

// The quotation list reads the shared list grammar (ADR 0089): a closed set of sorts, repeated statuses, an amount range,
// the needs-approval flag and the document number.
func TestParseQuotationList_W3(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	var got query.QuotationListFilter
	a := app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{},
		Queries: app.Queries{ListQuotationsPage: query.NewListQuotationsPageHandler(capturingQuotations{&got}, unusedLeadSource{})}}
	const base = "/api/v1/orders/quotations"

	code, body := listCall(t, a, tid, base)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "placed:desc", body.Sort)
	require.Equal(t, listquery.Sort{Key: "placed", Dir: listquery.Desc}, got.Sort)

	code, body = listCall(t, a, tid, base+"?sort=amount:asc&status=draft&status=approved&amount_min=100&amount_max=200&needs_approval=true&number=QT-0042")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "amount:asc", body.Sort)
	require.Equal(t, listquery.Sort{Key: "amount", Dir: listquery.Asc}, got.Sort)
	require.Equal(t, []string{"draft", "approved"}, got.Statuses)
	require.EqualValues(t, 100, *got.AmountMin)
	require.EqualValues(t, 200, *got.AmountMax)
	require.True(t, got.NeedsApproval)
	require.EqualValues(t, 42, *got.NumberSeq)

	for query, want := range map[string]string{
		"sort=bogus":                   "invalid_sort",
		"status=draft&status=shipped":  "invalid_status_filter",
		"amount_min=-1":                "invalid_amount_min",
		"amount_min=2&amount_max=1":    "invalid_amount_range",
		"needs_approval=yes":           "invalid_filter",
		"number=abc":                   "invalid_filter",
		"owner=none":                   "invalid_filter",
		"owner=abc":                    "invalid_filter",
		"placed_from=2026-13-01":       "invalid_placed_from",
		"customer=ab":                  "customer_query_too_short",
		"cursor=nonsense":              "invalid_cursor",
		"customer_lead_id=not-an-uuid": "invalid_customer_lead_id",
		"placed_to=2026-13-40":         "invalid_placed_to",
		"page_size=abc":                "invalid_page_size",
		"placed_from=2026-11-05&placed_to=2026-11-01": "invalid_placed_range",
	} {
		code, body = listCall(t, a, tid, base+"?"+query)
		require.Equal(t, http.StatusBadRequest, code, query)
		require.Equal(t, want, body.Error, query)
	}
}

// The order list reads the quotation list's grammar, plus invoiced, dispatched and short stock.
func TestParseOrderList_W3(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	var got query.OrderListFilter
	a := app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{},
		Queries: app.Queries{ListOrdersPage: query.NewListOrdersPageHandler(capturingOrders{&got}, unusedLeadSource{})}}
	const base = "/api/v1/orders/orders"
	perms := permission.IdentityPermissions.Orders.Orders
	call := func(target string) (int, listAnswer) {
		t.Helper()
		rec := routedAs(t, a, tid, []string{perms.Read, perms.ReadAll}, http.MethodGet, target, "")
		var body listAnswer
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
		return rec.Code, body
	}

	code, body := call(base)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "placed:desc", body.Sort)
	require.Equal(t, listquery.Sort{Key: "placed", Dir: listquery.Desc}, got.Sort)

	code, body = call(base + "?sort=amount:desc&status=confirmed&status=packed&amount_min=100&amount_max=200&invoiced=true&dispatched=true&stock=short&number=SO-0042")
	require.Equal(t, http.StatusOK, code, body.Error)
	require.Equal(t, "amount:desc", body.Sort)
	require.Equal(t, []string{"confirmed", "packed"}, got.Statuses)
	require.EqualValues(t, 100, *got.AmountMin)
	require.EqualValues(t, 200, *got.AmountMax)
	require.True(t, got.Invoiced)
	require.True(t, got.Dispatched)
	require.True(t, got.StockShort)
	require.EqualValues(t, 42, *got.NumberSeq)

	for query, want := range map[string]string{
		"sort=state:asc":   "invalid_sort",
		"status=shipped":   "invalid_status_filter",
		"invoiced=yes":     "invalid_filter",
		"dispatched=1":     "invalid_filter",
		"stock=plenty":     "invalid_filter",
		"number=abc":       "invalid_filter",
		"owner=none":       "invalid_filter",
		"amount_min=x":     "invalid_amount_min",
		"cursor=nonsense":  "invalid_cursor",
		"customer=ab":      "customer_query_too_short",
		"placed_to=junk":   "invalid_placed_to",
		"team=not-an-uuid": "invalid_filter",
	} {
		code, body = call(base + "?" + query)
		require.Equal(t, http.StatusBadRequest, code, query)
		require.Equal(t, want, body.Error, query)
	}
}
