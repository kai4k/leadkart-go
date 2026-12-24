package ports

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// capturingReceivables records the filter the Due list was read with.
type capturingReceivables struct{ got *query.ReceivableFilter }

func (c capturingReceivables) ListOpen(_ context.Context, _ tenancy.ID, f query.ReceivableFilter, _ pagination.Cursor, _ int) ([]query.ReceivableView, error) {
	*c.got = f
	return nil, nil
}

func (capturingReceivables) Get(context.Context, tenancy.ID, string) (query.ReceivableView, error) {
	return query.ReceivableView{}, query.ErrReceivableNotFound
}

func (capturingReceivables) Reminders(context.Context, tenancy.ID, string) ([]query.ReminderView, error) {
	return nil, nil
}

// The Due list reads the shared list grammar (ADR 0089): sorts by due date, outstanding and issue date, an issue date
// and an outstanding range, a cheque-in-hand flag and an invoice number prefix.
func TestParseReceivableList_W3(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	var got query.ReceivableFilter
	a := app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{},
		Queries: app.Queries{ListReceivables: query.NewListReceivablesPageHandler(capturingReceivables{&got}, unusedLeadSource{},
			query.WithPolicy(fixedChequePolicy{}), query.WithClock(func() time.Time { return time.Date(2027, 4, 30, 6, 0, 0, 0, time.UTC) }))}}
	const base = "/api/v1/orders/receivables"
	perms := permission.IdentityPermissions.Orders
	call := func(target string) (int, listAnswer) {
		t.Helper()
		rec := routedAs(t, a, tid, []string{perms.Payments.Read, perms.Orders.Read, perms.Orders.ReadAll}, http.MethodGet, target, "")
		var body listAnswer
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
		return rec.Code, body
	}

	code, body := call(base)
	require.Equal(t, http.StatusOK, code, body.Error)
	require.Equal(t, "due:asc", body.Sort)
	require.Equal(t, listquery.Sort{Key: "due", Dir: listquery.Asc}, got.Sort)

	code, body = call(base + "?sort=outstanding:desc&issued_from=2027-04-01&issued_to=2027-04-20&outstanding_min=100&outstanding_max=200&cheque_in_hand=true&number=%20INV")
	require.Equal(t, http.StatusOK, code, body.Error)
	require.Equal(t, "outstanding:desc", body.Sort)
	// the company's days, +05:30: from the start of the first to the start of the day after the last
	require.Equal(t, "2027-03-31T18:30:00Z", got.IssuedFrom.UTC().Format(time.RFC3339))
	require.Equal(t, "2027-04-20T18:30:00Z", got.IssuedTo.UTC().Format(time.RFC3339))
	require.EqualValues(t, 100, *got.OutstandingMin)
	require.EqualValues(t, 200, *got.OutstandingMax)
	require.True(t, got.ChequeInHand)
	require.Equal(t, "INV", got.NumberPrefix)

	for q, want := range map[string]string{
		"sort=bogus":                                  "invalid_sort",
		"sort=amount:desc":                            "invalid_sort",
		"outstanding_min=-1":                          "invalid_outstanding_min",
		"outstanding_min=2&outstanding_max=1":         "invalid_outstanding_range",
		"issued_from=2027-13-01":                      "invalid_issued_from",
		"issued_from=2027-02-02&issued_to=2027-02-01": "invalid_issued_range",
		"cheque_in_hand=yes":                          "invalid_filter",
		"owner=none":                                  "invalid_filter",
		"status=nope":                                 "invalid_status_filter",
		"bucket=nope":                                 "invalid_bucket_filter",
		"missing=nope":                                "invalid_missing_filter",
		"cursor=nonsense":                             "invalid_cursor",
		"customer=ab":                                 "customer_query_too_short",
	} {
		code, body = call(base + "?" + q)
		require.Equal(t, http.StatusBadRequest, code, q)
		require.Equal(t, want, body.Error, q)
	}
}

func (c capturingReceivables) CountOpen(context.Context, tenancy.ID, query.ReceivableFilter, int) (int, error) {
	return 0, nil
}
