package command_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount/bankaccounttest"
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
	list := query.NewListBankAccountsHandler(repo)
	get := query.NewGetBankAccountHandler(repo)

	fields := bankaccount.Fields{Name: "HDFC current", Bank: "HDFC Bank", IFSC: "HDFC0000123", AccountNumber: "50100012345678"}
	id, err := create.Handle(t.Context(), command.CreateBankAccountCommand{TenantID: "t1", Fields: fields, By: "m1"})
	require.NoError(t, err)
	_, err = create.Handle(t.Context(), command.CreateBankAccountCommand{TenantID: "t1", Fields: bankaccount.Fields{Name: "x"}, By: "m1"})
	require.ErrorIs(t, err, bankaccount.ErrInvalid)

	fields.Name = "HDFC main"
	require.NoError(t, update.Handle(t.Context(), command.UpdateBankAccountCommand{TenantID: "t1", ID: id, Fields: fields}))
	require.ErrorIs(t, update.Handle(t.Context(), command.UpdateBankAccountCommand{TenantID: "t2", ID: id, Fields: fields}), bankaccount.ErrNotFound, "another company's account is not found")

	v, err := get.Handle(t.Context(), "t1", id)
	require.NoError(t, err)
	require.Equal(t, "HDFC main", v.Name)
	require.Equal(t, "****5678", v.AccountNumberMasked, "the full number never leaves the server")

	require.NoError(t, active.Handle(t.Context(), command.SetBankAccountActiveCommand{TenantID: "t1", ID: id, Active: false}))
	require.NoError(t, active.Handle(t.Context(), command.SetBankAccountActiveCommand{TenantID: "t1", ID: id, Active: false}), "deactivating twice is a no-op")
	rows, err := list.Handle(t.Context(), "t1")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.False(t, rows[0].Active)
	rows, _ = list.Handle(t.Context(), "t2")
	require.Empty(t, rows)
}
