package ports

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

type capturingAccounts struct{ got *query.CustomerAccountFilter }

func (c capturingAccounts) ListAccounts(_ context.Context, _ tenancy.ID, f query.CustomerAccountFilter, _ pagination.Cursor, _ int) ([]query.CustomerAccountRow, error) {
	*c.got = f
	return nil, nil
}

// searchedBy records which lead search ran and answers one lead.
type searchedBy struct {
	got  *string
	lead string
}

func (s searchedBy) answer(kind, text string) ([]string, error) {
	*s.got = kind + ":" + text
	return []string{s.lead}, nil
}

func (searchedBy) Contacts(context.Context, tenancy.ID, []string) (map[string]leadcontact.Contact, error) {
	return map[string]leadcontact.Contact{}, nil
}

func (s searchedBy) SearchByName(_ context.Context, _ tenancy.ID, q string, _ int) ([]string, error) {
	return s.answer("name", q)
}

func (s searchedBy) SearchByNameAssignedTo(_ context.Context, _ tenancy.ID, q string, _ []string, _ int) ([]string, error) {
	return s.answer("name", q)
}

func (s searchedBy) SearchByPhone(_ context.Context, _ tenancy.ID, q string, _ int) ([]string, error) {
	return s.answer("phone", q)
}

func (s searchedBy) SearchByPhoneAssignedTo(_ context.Context, _ tenancy.ID, q string, _ []string, _ int) ([]string, error) {
	return s.answer("phone", q)
}

func (s searchedBy) SearchByGSTIN(_ context.Context, _ tenancy.ID, q string, _ int) ([]string, error) {
	return s.answer("gstin", q)
}

func (s searchedBy) SearchByGSTINAssignedTo(_ context.Context, _ tenancy.ID, q string, _ []string, _ int) ([]string, error) {
	return s.answer("gstin", q)
}

// The customers list reads the shared list grammar (ADR 0089): one sort, hold, over_limit and has_overdue, and one of
// name, phone or GSTIN, each resolved to lead ids.
func TestParseCustomerAccountList_W3(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	var got query.CustomerAccountFilter
	var searched string
	lead := uuid.NewString()
	a := app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{},
		Queries: app.Queries{ListCustomerAccounts: query.NewListCustomerAccountsHandler(capturingAccounts{&got}, unusedLeadSource{},
			query.WithPolicy(fixedChequePolicy{}), query.WithCustomers(searchedBy{&searched, lead}),
			query.WithClock(func() time.Time { return time.Date(2027, 4, 30, 6, 0, 0, 0, time.UTC) }))}}
	const base = "/api/v1/orders/customer-accounts"
	perms := permission.IdentityPermissions.Orders
	call := func(target string) (int, listAnswer) {
		t.Helper()
		got, searched = query.CustomerAccountFilter{}, ""
		rec := routedAs(t, a, tid, []string{perms.Payments.Read, perms.Orders.Read, perms.Orders.ReadAll}, http.MethodGet, target, "")
		var body listAnswer
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
		return rec.Code, body
	}

	code, body := call(base)
	require.Equal(t, http.StatusOK, code, body.Error)
	require.Equal(t, "oldest_due:asc", body.Sort)
	require.False(t, got.RestrictToLeads)

	code, body = call(base + "?sort=oldest_due:asc&hold=on&over_limit=true&has_overdue=true")
	require.Equal(t, http.StatusOK, code, body.Error)
	require.Equal(t, "on", got.Hold)
	require.True(t, got.OverLimit)
	require.True(t, got.HasOverdue)
	require.False(t, got.ByOutstanding)

	code, body = call(base + "?sort=outstanding:desc")
	require.Equal(t, http.StatusOK, code, body.Error)
	require.Equal(t, "outstanding:desc", body.Sort)
	require.True(t, got.ByOutstanding)

	for q, want := range map[string]string{
		"customer=%20gupta%20":  "name:gupta",
		"phone=98765":           "phone:98765",
		"gstin=09aaacg1234a1z5": "gstin:09AAACG1234A1Z5",
	} {
		code, body = call(base + "?" + q)
		require.Equal(t, http.StatusOK, code, body.Error)
		require.Equal(t, want, searched, q)
		require.True(t, got.RestrictToLeads, q)
		require.Equal(t, []string{lead}, got.LeadIDs, q)
	}

	for q, want := range map[string]string{
		"sort=bogus":                        "invalid_sort",
		"hold=yes":                          "invalid_filter",
		"over_limit=1":                      "invalid_filter",
		"has_overdue=no":                    "invalid_filter",
		"owner=none":                        "invalid_filter",
		"cursor=nonsense":                   "invalid_cursor",
		"customer=ab":                       "customer_query_too_short",
		"gstin=09AAACG":                     "search_query_too_short",
		"phone=12":                          "phone_query_too_short",
		"phone=98765&customer=gupta":        "invalid_filter",
		"phone=98765&gstin=09AAACG1234A1Z5": "invalid_filter",
	} {
		code, body = call(base + "?" + q)
		require.Equal(t, http.StatusBadRequest, code, q)
		require.Equal(t, want, body.Error, q)
	}
}

func (c capturingAccounts) CountAccounts(context.Context, tenancy.ID, query.CustomerAccountFilter, int) (int, error) {
	return 0, nil
}
