package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount/bankaccounttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestBankAccounts_CreateEditDeactivateAndRead(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return at }
	repo := bankaccounttest.NewFakeRepository()
	n := 0
	create := command.NewCreateBankAccountHandler(repo, clock, func() bankaccount.ID { n++; return bankaccount.ID(string(rune('a' + n))) })
	update := command.NewUpdateBankAccountHandler(repo, clock)
	active := command.NewSetBankAccountActiveHandler(repo, clock)
	get := query.NewGetBankAccountHandler(repo)
	var lastID bankaccount.ID
	list := query.NewListBankAccountsHandler(fakeAccountsReader{get: func(ctx context.Context) query.BankAccountView {
		v, _ := get.Handle(ctx, query.GetBankAccountQuery{TenantID: "t1", ID: lastID})
		return v
	}})

	fields := bankaccount.Fields{Name: "HDFC current", Bank: "HDFC Bank", IFSC: "HDFC0000123", AccountNumber: "50100012345678"}
	id, err := create.Handle(t.Context(), command.CreateBankAccountCommand{TenantID: "t1", Fields: fields, By: "m1"})
	require.NoError(t, err)
	_, err = create.Handle(t.Context(), command.CreateBankAccountCommand{TenantID: "t1", Fields: bankaccount.Fields{Name: "x"}, By: "m1"})
	require.ErrorIs(t, err, bankaccount.ErrInvalid)

	fields.Name = "HDFC main"
	require.NoError(t, update.Handle(t.Context(), command.UpdateBankAccountCommand{TenantID: "t1", ID: id, Fields: fields}))
	require.ErrorIs(t, update.Handle(t.Context(), command.UpdateBankAccountCommand{TenantID: "t2", ID: id, Fields: fields}), bankaccount.ErrNotFound, "another company's account is not found")

	lastID = id
	v, err := get.Handle(t.Context(), query.GetBankAccountQuery{TenantID: "t1", ID: id})
	require.NoError(t, err)
	require.Equal(t, "HDFC main", v.Name)
	require.Equal(t, "****5678", v.AccountNumberMasked, "the full number never leaves the server")

	require.NoError(t, active.Handle(t.Context(), command.SetBankAccountActiveCommand{TenantID: "t1", ID: id, Active: false}))
	require.NoError(t, active.Handle(t.Context(), command.SetBankAccountActiveCommand{TenantID: "t1", ID: id, Active: false}), "deactivating twice is a no-op")
	v, err = get.Handle(t.Context(), query.GetBankAccountQuery{TenantID: "t1", ID: id})
	require.NoError(t, err)
	require.False(t, v.Active)
	require.NoError(t, active.Handle(t.Context(), command.SetBankAccountActiveCommand{TenantID: "t1", ID: id, Active: true}))
	v, _ = get.Handle(t.Context(), query.GetBankAccountQuery{TenantID: "t1", ID: id})
	require.True(t, v.Active)

	// the paged list reads through its reader and clamps the page
	rows, err := list.Handle(t.Context(), query.ListBankAccountsQuery{TenantID: "t1", PageSize: 1})
	require.NoError(t, err)
	require.Len(t, rows.Items, 1)
	require.False(t, rows.HasMore)
	_, err = list.Handle(t.Context(), query.ListBankAccountsQuery{})
	require.Error(t, err, "a tenant is required")
}

// fakeAccountsReader serves the accounts of the repository the handlers wrote to, newest first.
type fakeAccountsReader struct {
	get func(context.Context) query.BankAccountView
}

func (f fakeAccountsReader) ListPage(ctx context.Context, _ tenant.ID, _ pagination.Cursor, _ int) ([]query.BankAccountView, error) {
	return []query.BankAccountView{f.get(ctx)}, nil
}
