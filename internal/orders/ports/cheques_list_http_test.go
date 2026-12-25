package ports

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
)

// capturingCheques records the filter the cheque register was read with.
type capturingCheques struct{ got *query.ChequeFilter }

// CountCheques satisfies the reader; no test here counts.
func (capturingCheques) CountCheques(context.Context, tenancy.ID, query.ChequeFilter, int) (int, error) {
	return 0, nil
}

func (c capturingCheques) ListCheques(_ context.Context, _ tenancy.ID, f query.ChequeFilter, _ pagination.Cursor, _ int) ([]*cheque.Cheque, error) {
	*c.got = f
	return nil, nil
}

func (capturingCheques) OrderRefs(context.Context, tenancy.ID, []string) (map[string]query.OrderRef, error) {
	return map[string]query.OrderRef{}, nil
}

type fixedChequePolicy struct{}

func (fixedChequePolicy) ReadPolicy(context.Context, tenancy.ID) (commercepolicy.Versioned, error) {
	return commercepolicy.Initial(), nil // +05:30
}

// The cheque register reads the shared list grammar (ADR 0089): sorts by cheque date and amount, a date and an amount
// range, a bank and a cheque number prefix. The history lists default to the newest date.
func TestParseChequeList_W3(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	var got query.ChequeFilter
	a := app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{},
		Queries: app.Queries{ListCheques: query.NewListChequesPageHandler(capturingCheques{&got}, unusedLeadSource{},
			query.WithPolicy(fixedChequePolicy{}), query.WithClock(func() time.Time { return time.Date(2027, 4, 30, 6, 0, 0, 0, time.UTC) }))}}
	const base = "/api/v1/orders/cheques"
	perms := permission.IdentityPermissions.Orders
	call := func(target string) (int, listAnswer) {
		t.Helper()
		rec := routedAs(t, a, tid, []string{perms.Payments.Read, perms.Orders.Read, perms.Orders.ReadAll}, http.MethodGet, target, "")
		var body listAnswer
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
		return rec.Code, body
	}
	date := func(p *time.Time) string {
		if p == nil {
			return ""
		}
		return p.Format(time.DateOnly)
	}

	code, body := call(base)
	require.Equal(t, http.StatusOK, code, body.Error)
	require.Equal(t, "cheque_date:asc", body.Sort)
	require.Equal(t, listquery.Sort{Key: "cheque_date", Dir: listquery.Asc}, got.Sort)

	for view, want := range map[string]string{"cleared": "cheque_date:desc", "bounced": "cheque_date:desc", "in_clearing": "cheque_date:asc"} {
		code, body = call(base + "?view=" + view)
		require.Equal(t, http.StatusOK, code, view)
		require.Equal(t, want, body.Sort, view)
	}

	code, body = call(base + "?sort=amount:desc&cheque_from=2027-04-01&cheque_to=2027-04-20&amount_min=100&amount_max=200&bank=%20HDFC&number=0012")
	require.Equal(t, http.StatusOK, code, body.Error)
	require.Equal(t, "amount:desc", body.Sort)
	require.Equal(t, "2027-04-20", date(got.DueBy))
	require.Equal(t, "2027-03-31", date(got.DatedAfter))
	require.EqualValues(t, 100, *got.AmountMin)
	require.EqualValues(t, 200, *got.AmountMax)
	require.Equal(t, "hdfc", got.BankPrefix)
	require.Equal(t, "0012", got.NumberPrefix)

	// the bank prefix folds case and spacing as the stored drawee key does
	code, body = call(base + "?bank=State%20%20%20Bank")
	require.Equal(t, http.StatusOK, code, body.Error)
	require.Equal(t, "state bank", got.BankPrefix)

	// a view's own date range and the asked one intersect
	code, _ = call(base + "?view=to_deposit&cheque_to=2027-12-31&cheque_from=2027-01-01")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "2027-04-30", date(got.DueBy))
	require.Equal(t, "2027-01-29", date(got.DatedAfter))

	for q, want := range map[string]string{
		"sort=bogus":                                  "invalid_sort",
		"amount_min=-1":                               "invalid_amount_min",
		"amount_min=2&amount_max=1":                   "invalid_amount_range",
		"cheque_from=2027-13-01":                      "invalid_cheque_from",
		"cheque_from=2027-02-02&cheque_to=2027-02-01": "invalid_cheque_range",
		"number=12a":                                  "invalid_filter",
		"number=1234567":                              "search_query_too_long",
		"view=nope":                                   "invalid_cheque_view",
		"cursor=nonsense":                             "invalid_cursor",
		"customer=ab":                                 "customer_query_too_short",
	} {
		code, body = call(base + "?" + q)
		require.Equal(t, http.StatusBadRequest, code, q)
		require.Equal(t, want, body.Error, q)
	}
}
