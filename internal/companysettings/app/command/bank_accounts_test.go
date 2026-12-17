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
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/commercesettings/commercesettingstest"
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

func TestCompanySettingsConstructors_PanicOnNilNow(t *testing.T) {
	t.Parallel()
	repo := commercesettingstest.NewFakeRepository()
	accounts := bankaccounttest.NewFakeRepository()
	newID := func() string { return "id" }
	for name, build := range map[string]func(){
		"NewCreateBankAccountHandler":       func() { command.NewCreateBankAccountHandler(accounts, nil, func() bankaccount.ID { return "a" }) },
		"NewUpdateBankAccountHandler":       func() { command.NewUpdateBankAccountHandler(accounts, nil) },
		"NewSetBankAccountActiveHandler":    func() { command.NewSetBankAccountActiveHandler(accounts, nil) },
		"NewChangeSettingsHandler":          func() { command.NewChangeSettingsHandler(repo, noUsage{}, fakeSeries{}, nil) },
		"NewAddGSTRateHandler":              func() { command.NewAddGSTRateHandler(repo, nil, newID) },
		"NewUpdateGSTRateHandler":           func() { command.NewUpdateGSTRateHandler(repo, nil) },
		"NewRepublishHandler":               func() { command.NewRepublishHandler(repo, nil) },
		"NewAddScheduleClassHandler":        func() { command.NewAddScheduleClassHandler(repo, nil, newID) },
		"NewRenameScheduleClassHandler":     func() { command.NewRenameScheduleClassHandler(repo, nil) },
		"NewDeactivateScheduleClassHandler": func() { command.NewDeactivateScheduleClassHandler(repo, nil) },
		"NewReactivateScheduleClassHandler": func() { command.NewReactivateScheduleClassHandler(repo, nil) },
	} {
		require.PanicsWithValue(t, "command: "+name+" now required", build)
	}
}

// noUsage is a ScheduleUsageReader with nothing to report: the nil-now row must reach the clock check.
type noUsage struct{}

func (noUsage) ProductsWithSchedule(context.Context, tenant.ID) (int64, error) { return 0, nil }
