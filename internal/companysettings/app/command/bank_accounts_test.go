package command_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount/bankaccounttest"
)

func newBankAccountHandlers() (bankaccount.Repository, command.CreateBankAccountHandler, command.UpdateBankAccountHandler, command.SetBankAccountActiveHandler) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return at }
	repo := bankaccounttest.NewFakeRepository()
	return repo,
		command.NewCreateBankAccountHandler(repo, clock, func() bankaccount.ID { return "acc1" }),
		command.NewUpdateBankAccountHandler(repo, clock),
		command.NewSetBankAccountActiveHandler(repo, clock)
}

var validAccount = bankaccount.Fields{Name: "HDFC current", Bank: "HDFC Bank", IFSC: "HDFC0000123", AccountNumber: "50100012345678"}

func TestSaveBankAccount_CreateRefusesAnInvalidAccountAndStoresNothing(t *testing.T) {
	t.Parallel()
	repo, create, _, _ := newBankAccountHandlers()
	_, err := create.Handle(t.Context(), command.CreateBankAccountCommand{TenantID: "t1", Fields: bankaccount.Fields{Name: "x"}, By: "m1"})
	require.ErrorIs(t, err, bankaccount.ErrInvalid)
	_, err = repo.GetByID(t.Context(), "t1", "acc1")
	require.ErrorIs(t, err, bankaccount.ErrNotFound)
}

func TestSaveBankAccount_UpdateChangesTheFieldsOfTheCompanysOwnAccountOnly(t *testing.T) {
	t.Parallel()
	repo, create, update, _ := newBankAccountHandlers()
	id, err := create.Handle(t.Context(), command.CreateBankAccountCommand{TenantID: "t1", Fields: validAccount, By: "m1"})
	require.NoError(t, err)

	renamed := validAccount
	renamed.Name = "HDFC main"
	require.NoError(t, update.Handle(t.Context(), command.UpdateBankAccountCommand{TenantID: "t1", ID: id, Fields: renamed}))
	a, err := repo.GetByID(t.Context(), "t1", id)
	require.NoError(t, err)
	require.Equal(t, "HDFC main", a.Fields().Name)

	require.ErrorIs(t, update.Handle(t.Context(), command.UpdateBankAccountCommand{TenantID: "t2", ID: id, Fields: renamed}), bankaccount.ErrNotFound)
	require.ErrorIs(t, update.Handle(t.Context(), command.UpdateBankAccountCommand{TenantID: "t1", ID: id, Fields: bankaccount.Fields{Name: "x"}}), bankaccount.ErrInvalid)
}

func TestSaveBankAccount_ActiveFlagFlipsAndTwiceIsANoOp(t *testing.T) {
	t.Parallel()
	repo, create, _, active := newBankAccountHandlers()
	id, err := create.Handle(t.Context(), command.CreateBankAccountCommand{TenantID: "t1", Fields: validAccount, By: "m1"})
	require.NoError(t, err)

	for range 2 {
		require.NoError(t, active.Handle(t.Context(), command.SetBankAccountActiveCommand{TenantID: "t1", ID: id, Active: false}))
	}
	a, _ := repo.GetByID(t.Context(), "t1", id)
	require.False(t, a.Active(), "an account is deactivated, never deleted")
	require.NoError(t, active.Handle(t.Context(), command.SetBankAccountActiveCommand{TenantID: "t1", ID: id, Active: true}))
	a, _ = repo.GetByID(t.Context(), "t1", id)
	require.True(t, a.Active())
}
