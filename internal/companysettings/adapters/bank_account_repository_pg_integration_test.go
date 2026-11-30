//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): the company's bank accounts and their keyset list against
// real Postgres under RLS (the list's plan is in bank_account_explain_integration_test.go).
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts + package-level
//   `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:parallel-safe — tenants are minted per test and every assertion concerns only them.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

func TestBankAccounts_RoundTrip_EditDeactivate_PagedNewestFirst_AndRLS(t *testing.T) {
	t.Parallel()
	p := pool(t)
	repo := adapters.NewBankAccountRepository(p, pg.NewTransactor(p))
	tid, other := seedTenant(t, p), seedTenant(t, p)
	by := membership.ID(uuid.NewString())
	fields := func(name string) bankaccount.Fields {
		return bankaccount.Fields{Name: name, Bank: "HDFC Bank", Branch: "Andheri", IFSC: "HDFC0000123", AccountNumber: "50100012345678"}
	}

	var ids []bankaccount.ID
	for i, name := range []string{"HDFC current", "ICICI savings", "SBI cash credit"} {
		a, err := bankaccount.NewAccount(bankaccount.ID(uuid.NewString()), tid, fields(name), by, fixedNow.Add(time.Duration(i)*time.Minute))
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), a))
		ids = append(ids, a.ID())
	}

	got, err := repo.GetByID(t.Context(), tid, ids[0])
	require.NoError(t, err)
	require.Equal(t, "HDFC current, HDFC Bank, Andheri, ****5678", got.Label())
	_, err = repo.GetByID(t.Context(), other, ids[0])
	require.ErrorIs(t, err, bankaccount.ErrNotFound, "another company cannot read it")

	require.NoError(t, repo.UpdateByID(t.Context(), tid, ids[1], func(a *bankaccount.Account) (bool, error) {
		a.Deactivate(fixedNow.Add(time.Hour))
		return true, a.Edit(fields("ICICI main"), fixedNow.Add(time.Hour))
	}))
	got, _ = repo.GetByID(t.Context(), tid, ids[1])
	require.False(t, got.Active())
	require.Equal(t, "ICICI main", got.Fields().Name)
	require.ErrorIs(t, repo.UpdateByID(t.Context(), tid, bankaccount.ID(uuid.NewString()), func(*bankaccount.Account) (bool, error) { return true, nil }), bankaccount.ErrNotFound)

	first, err := repo.ListPage(t.Context(), tid, pagination.Cursor{}, 2)
	require.NoError(t, err)
	require.Len(t, first, 2)
	require.Equal(t, ids[2].String(), first[0].ID, "newest first")
	require.Equal(t, ids[1].String(), first[1].ID)
	require.Equal(t, "****5678", first[0].AccountNumberMasked)
	next, err := repo.ListPage(t.Context(), tid, pagination.Cursor{SortValue: first[1].CreatedAt, ID: first[1].ID}, 2)
	require.NoError(t, err)
	require.Len(t, next, 1)
	require.Equal(t, ids[0].String(), next[0].ID)
	none, err := repo.ListPage(t.Context(), other, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, none)
}
