package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

type accountsListFake struct {
	rows []query.CustomerAccountRow
	got  query.CustomerAccountFilter
	n    int
}

func (f *accountsListFake) ListAccounts(_ context.Context, _ tenancy.ID, fl query.CustomerAccountFilter, _ pagination.Cursor, _ int) ([]query.CustomerAccountRow, error) {
	f.n++
	f.got = fl
	out := make([]query.CustomerAccountRow, len(f.rows))
	copy(out, f.rows)
	return out, nil
}

// RCV-I12: the customers list applies the caller's lead scope (a restricted scope that sees no lead
// reads nothing) and says what applies to each customer: their own terms and limit, else the company's.
func TestListCustomerAccounts_ScopeAndEffectiveTerms(t *testing.T) {
	t.Parallel()
	terms := 60
	rows := &accountsListFake{rows: []query.CustomerAccountRow{
		{CustomerLeadID: "l-me", OutstandingPaise: 500},
		{CustomerLeadID: "l-report", TermsDays: &terms},
	}}
	leads := &leadsFake{assignee: map[string]string{"l-me": scopeMe, "l-report": scopeReport}}
	h := query.NewListCustomerAccountsHandler(rows, leads, query.WithPolicy(fixedPolicy{offset: 330}))

	page, err := h.Handle(t.Context(), query.ListCustomerAccountsQuery{TenantID: scopeTenant, PageSize: 10,
		Scope: scopeOf(t, leadscope.Input{MembershipID: scopeMe, Team: true})})
	require.NoError(t, err)
	require.True(t, rows.got.RestrictToLeads)
	require.ElementsMatch(t, []string{"l-me", "l-report"}, rows.got.LeadIDs)
	require.Len(t, page.Items, 2)
	require.Equal(t, 30, page.Items[0].EffectiveTermsDays, "the company default")
	require.Equal(t, 60, page.Items[1].EffectiveTermsDays, "the customer's own")

	none := &accountsListFake{rows: rows.rows}
	h = query.NewListCustomerAccountsHandler(none, &leadsFake{}, query.WithPolicy(fixedPolicy{offset: 330}))
	page, err = h.Handle(t.Context(), query.ListCustomerAccountsQuery{TenantID: scopeTenant, PageSize: 10,
		Scope: scopeOf(t, leadscope.Input{MembershipID: scopeMe})})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.Zero(t, none.n, "a scope that sees no lead reads nothing")
}

// RCV-M27: an order confirmed past a credit hold names its overrider, so the web needs no second read.
func TestGetOrderHandler_NamesTheCreditOverrider(t *testing.T) {
	t.Parallel()
	lead := "0190a000-0000-7000-8000-0000000000a1"
	repo, id := newScopedOrder(t, lead)
	require.NoError(t, repo.UpdateByID(t.Context(), scopeTenant, id, func(o *order.Order) (bool, error) {
		return true, o.RecordCreditOverride(scopeMe, "owner approved", time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
	}))
	h := query.NewGetOrderHandler(repo, &leadsFake{assignee: map[string]string{lead: scopeMe}}, query.WithMemberNames(memberNamesFake{scopeMe: "Asha Rao"}))
	v, err := h.Handle(t.Context(), query.GetOrderQuery{TenantID: scopeTenant, OrderID: id, Scope: scopeOf(t, leadscope.Input{MembershipID: scopeMe})})
	require.NoError(t, err)
	require.Equal(t, scopeMe, v.CreditOverrideBy)
	require.Equal(t, "Asha Rao", v.CreditOverrideByName)
}

type memberNamesFake map[string]string

func (f memberNamesFake) MemberNames(_ context.Context, _ tenancy.ID, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		if n, ok := f[id]; ok {
			out[id] = n
		}
	}
	return out, nil
}

func (f *accountsListFake) CountAccounts(context.Context, tenancy.ID, query.CustomerAccountFilter, int) (int, error) {
	return 0, nil
}

type noAccount struct{}

func (noAccount) GetByID(_ context.Context, tid tenancy.ID, leadID string) (*customeraccount.Account, error) {
	return customeraccount.NewAccount(tid, leadID)
}

type fixedExposure struct {
	customeraccount.ExposureReader
	ex customeraccount.Exposure
}

func (f fixedExposure) Exposure(context.Context, tenancy.ID, string, time.Time) (customeraccount.Exposure, error) {
	return f.ex, nil
}

// The limit is judged on bills and unbilled orders together; the account says how much is unbilled, so that
// part is never shown as money owed.
func TestGetCustomerAccount_NamesTheUnbilledPart(t *testing.T) {
	t.Parallel()
	h := query.NewGetCustomerAccountHandler(noAccount{},
		fixedExposure{ex: customeraccount.Exposure{ReceivablePaise: 770500, UnbilledPaise: 462000}},
		&leadsFake{assignee: map[string]string{"l1": scopeMe}}, query.WithPolicy(fixedPolicy{offset: 330}))
	v, err := h.Handle(t.Context(), query.GetCustomerAccountQuery{TenantID: scopeTenant, CustomerLeadID: "l1",
		Scope: scopeOf(t, leadscope.Input{MembershipID: scopeMe})})
	require.NoError(t, err)
	require.Equal(t, int64(1232500), v.ExposurePaise)
	require.Equal(t, int64(462000), v.UnbilledPaise)
}
