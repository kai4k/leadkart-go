package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount/bankaccounttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type pagedAccounts struct{ rows []query.BankAccountView }

func (p pagedAccounts) ListPage(_ context.Context, _ tenant.ID, _ pagination.Cursor, limit int) ([]query.BankAccountView, error) {
	return p.rows[:min(limit, len(p.rows))], nil
}

func TestListBankAccountsHandler_PagesAndReportsMore(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rows := []query.BankAccountView{{ID: "a", CreatedAt: at}, {ID: "b", CreatedAt: at}, {ID: "c", CreatedAt: at}}
	h := query.NewListBankAccountsHandler(pagedAccounts{rows})

	page, err := h.Handle(t.Context(), query.ListBankAccountsQuery{TenantID: "t1", PageSize: 2})
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.True(t, page.HasMore, "a third row exists past the page")

	empty, err := query.NewListBankAccountsHandler(pagedAccounts{}).Handle(t.Context(), query.ListBankAccountsQuery{TenantID: "t1"})
	require.NoError(t, err)
	require.NotNil(t, empty.Items, "an empty page lists as [], not null")

	_, err = h.Handle(t.Context(), query.ListBankAccountsQuery{})
	require.Error(t, err, "a tenant is required")
}

func TestGetBankAccountHandler_MasksTheNumberAndScopesToTheCompany(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	repo := bankaccounttest.NewFakeRepository()
	a, err := bankaccount.NewAccount("acc1", "t1", bankaccount.Fields{Name: "HDFC", Bank: "HDFC Bank", IFSC: "HDFC0000123", AccountNumber: "50100012345678"}, membership.ID("m1"), at)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), a))
	h := query.NewGetBankAccountHandler(repo)

	v, err := h.Handle(t.Context(), query.GetBankAccountQuery{TenantID: "t1", ID: "acc1"})
	require.NoError(t, err)
	require.Equal(t, "****5678", v.AccountNumberMasked)

	_, err = h.Handle(t.Context(), query.GetBankAccountQuery{TenantID: "t2", ID: "acc1"})
	require.ErrorIs(t, err, bankaccount.ErrNotFound)
}
