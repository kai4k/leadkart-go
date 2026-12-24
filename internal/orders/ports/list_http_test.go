package ports

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// capturingOrders records the filter the order list was read with.
type capturingOrders struct{ got *query.OrderListFilter }

func (c capturingOrders) ListOrders(_ context.Context, _ tenancy.ID, f query.OrderListFilter, _ pagination.Cursor, _ int) ([]query.OrderView, error) {
	*c.got = f
	return nil, nil
}

// The order list's stock filter takes only "short": anything else is refused, never ignored (an ignored filter would
// list every order as if it were short).
func TestOrdersHTTP_UnknownStockFilterIs400(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	var got query.OrderListFilter
	a := app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{},
		Queries: app.Queries{ListOrdersPage: query.NewListOrdersPageHandler(capturingOrders{&got}, unusedLeadSource{})}}

	rec := routedAs(t, a, tid, wholeCompany(), http.MethodGet, "/api/v1/orders/orders?stock=held", "")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	var body struct {
		Error  string              `json:"error"`
		Errors map[string][]string `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "invalid_filter", body.Error)
	require.NotEmpty(t, body.Errors["stock"])

	rec = routedAs(t, a, tid, wholeCompany(), http.MethodGet, "/api/v1/orders/orders?stock=short", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.True(t, got.StockShort)
}

func (c capturingOrders) CountOrders(context.Context, tenancy.ID, query.OrderListFilter, int) (int, error) {
	return 0, nil
}
