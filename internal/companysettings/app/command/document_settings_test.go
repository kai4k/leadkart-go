package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount/bankaccounttest"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings/documentsettingstest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const (
	logoFile      = "01900000-0000-7000-8000-000000000001"
	signatureFile = "01900000-0000-7000-8000-000000000002"
	missingFile   = "01900000-0000-7000-8000-000000000003"
	printAccount  = bankaccount.ID("01900000-0000-7000-8000-000000000004")
)

type fakeFiles map[string]string

func (f fakeFiles) FileInfo(_ context.Context, _ tenant.ID, id string) (string, bool, error) {
	purpose, ok := f[id]
	return purpose, ok, nil
}

func requireRefused(t *testing.T, err error, field, code string) {
	t.Helper()
	require.ErrorIs(t, err, documentsettings.ErrInvalid)
	fe, ok := fieldcheck.Of(err)
	require.True(t, ok, "no field in %v", err)
	require.Equal(t, field, fe.Field)
	require.Equal(t, code, fe.Code)
}

func TestSaveDocumentSettings_FilesAndBankChecked(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return at }
	accounts := bankaccounttest.NewFakeRepository()
	a, err := bankaccount.NewAccount(printAccount, "t1", bankaccount.Fields{Name: "HDFC current", Bank: "HDFC Bank", IFSC: "HDFC0000123", AccountNumber: "50100012345678"}, "m1", at)
	require.NoError(t, err)
	require.NoError(t, accounts.Add(t.Context(), a))
	settings := documentsettingstest.NewFakeRepository()
	files := fakeFiles{logoFile: "letterhead_logo", signatureFile: "signature"}
	save := command.NewSaveDocumentSettingsHandler(settings, accounts, files, clock)
	get := query.NewGetDocumentSettingsHandler(settings, accounts)
	prints := query.NewPrintSettingsHandler(settings, accounts)
	labels := query.NewCopyLabelsHandler(settings)
	cmd := func(f documentsettings.Fields, version int64) command.SaveDocumentSettingsCommand {
		return command.SaveDocumentSettingsCommand{TenantID: "t1", Fields: f, ExpectedVersion: version}
	}

	for _, tc := range []struct {
		fields      documentsettings.Fields
		field, code string
	}{
		{documentsettings.Fields{LogoFileID: missingFile}, "logo_file_id", "not_found"},
		{documentsettings.Fields{LogoFileID: signatureFile}, "logo_file_id", "wrong_purpose"},
		{documentsettings.Fields{SignatureFileID: logoFile}, "signature_file_id", "wrong_purpose"},
		{documentsettings.Fields{PrintBankAccountID: missingFile}, "print_bank_account_id", "not_found"},
	} {
		requireRefused(t, save.Handle(t.Context(), cmd(tc.fields, 0)), tc.field, tc.code)
	}

	f := documentsettings.Fields{LogoFileID: logoFile, SignatureFileID: signatureFile, PrintBankAccountID: printAccount.String()}
	require.NoError(t, save.Handle(t.Context(), cmd(f, 0)))
	require.ErrorIs(t, save.Handle(t.Context(), cmd(f, 0)), documentsettings.ErrVersionConflict)

	v, err := get.Handle(t.Context(), query.GetDocumentSettingsQuery{TenantID: "t1"})
	require.NoError(t, err)
	require.Equal(t, int64(1), v.Version)
	require.Equal(t, "****5678", v.PrintBank.AccountNumberMasked)
	p, err := prints.Handle(t.Context(), query.PrintSettingsQuery{TenantID: "t1"})
	require.NoError(t, err)
	require.Equal(t, "50100012345678", p.Bank.AccountNumber, "a printed document carries the full number")
	got, err := labels.Handle(t.Context(), query.CopyLabelsQuery{TenantID: "t1", Kind: "packing-slip"})
	require.NoError(t, err)
	require.Equal(t, []string{"Original", "Duplicate"}, got)

	require.NoError(t, accounts.UpdateByID(t.Context(), "t1", printAccount, func(a *bankaccount.Account) (bool, error) {
		a.Deactivate(at)
		return true, nil
	}))
	p, err = prints.Handle(t.Context(), query.PrintSettingsQuery{TenantID: "t1"})
	require.NoError(t, err)
	require.Nil(t, p.Bank, "an inactive account is not printed")
	requireRefused(t, save.Handle(t.Context(), cmd(f, 1)), "print_bank_account_id", "inactive")
}
