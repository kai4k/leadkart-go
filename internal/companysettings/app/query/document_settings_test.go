package query_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount/bankaccounttest"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings/documentsettingstest"
)

// A company that has saved nothing is answered the defaults at version 0 by all three reads.
func TestDocumentSettingsQueries_UnsavedCompanyGetsDefaults(t *testing.T) {
	t.Parallel()
	settings := documentsettingstest.NewFakeRepository()
	accounts := bankaccounttest.NewFakeRepository()

	got, err := query.NewGetDocumentSettingsHandler(settings, accounts).Handle(t.Context(), query.GetDocumentSettingsQuery{TenantID: "t1"})
	require.NoError(t, err)
	require.Equal(t, int64(0), got.Version)
	require.Equal(t, documentsettings.DefaultSignatoryTitle, got.Fields.SignatoryTitle)
	require.Nil(t, got.PrintBank)

	printed, err := query.NewPrintSettingsHandler(settings, accounts).Handle(t.Context(), query.PrintSettingsQuery{TenantID: "t1"})
	require.NoError(t, err)
	require.Nil(t, printed.Bank)

	labels, err := query.NewCopyLabelsHandler(settings).Handle(t.Context(), query.CopyLabelsQuery{TenantID: "t1", Kind: "invoice"})
	require.NoError(t, err)
	require.Len(t, labels, 3)
}
