package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount/bankaccounttest"
)

// A deposit slip hands the bank the account number in full, also for an account switched off since.
func TestPrintBankAccount_AnswersTheFullNumber(t *testing.T) {
	t.Parallel()
	accounts := bankaccounttest.NewFakeRepository()
	a, err := bankaccount.NewAccount("acc1", "t1", bankaccount.Fields{Name: "HDFC current", Bank: "HDFC Bank", IFSC: "HDFC0000123", AccountNumber: "50100012345678"}, "m1", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.NoError(t, accounts.Add(t.Context(), a))

	got, err := query.NewPrintBankAccountHandler(accounts).Handle(t.Context(), query.PrintBankAccountQuery{TenantID: "t1", AccountID: "acc1"})

	require.NoError(t, err)
	assert.Equal(t, query.BankLines{Name: "HDFC current", Bank: "HDFC Bank", IFSC: "HDFC0000123", AccountNumber: "50100012345678"}, got)

	_, err = query.NewPrintBankAccountHandler(accounts).Handle(t.Context(), query.PrintBankAccountQuery{TenantID: "t1", AccountID: "nope"})
	assert.ErrorIs(t, err, bankaccount.ErrNotFound)
}
