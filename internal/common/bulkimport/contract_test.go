package bulkimport_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// The closed list is the workbook kinds plus users and the platform's contact upload (design 2026-12-12 §4.3): customers,
// opening_receivables and opening_payables are kinds of their own; leads (no route) and opening_bills
// (split by party kind) are not kinds.
func TestKinds_ClosedListHasTheWorkbookKinds(t *testing.T) {
	t.Parallel()
	require.Equal(t, []bulkimport.Kind{
		"suppliers", "products", "batches", "users", "customers", "leads", "lead_follow_ups", "customer_accounts", "opening_receivables", "opening_payables", "platform_contacts",
	}, bulkimport.Kinds())
	for _, k := range bulkimport.Kinds() {
		got, ok := bulkimport.ParseKind(string(k))
		require.True(t, ok, k)
		require.Equal(t, k, got)
	}
	for _, s := range []string{"orders", "", "Users", " users", "opening_bills"} {
		_, ok := bulkimport.ParseKind(s)
		require.False(t, ok, s)
	}
	// Kinds answers a copy: a caller cannot change the closed list.
	ks := bulkimport.Kinds()
	ks[0] = "orders"
	require.Equal(t, bulkimport.KindSuppliers, bulkimport.Kinds()[0])
}

func TestCodes_WireValues(t *testing.T) {
	t.Parallel()
	require.Equal(t, 500, bulkimport.MaxRows)
	require.Equal(t, 255, bulkimport.MaxFileNameRunes)
	for got, want := range map[string]string{
		bulkimport.ErrCodeChunkRefused: "import_chunk_refused", bulkimport.ErrCodeRateLimited: "import_rate_limited",
		bulkimport.ErrCodeTooLarge: "import_chunk_too_large", bulkimport.ErrCodeInvalidRequest: "import_request_invalid",
		bulkimport.ErrCodeConflict: "import_conflict", bulkimport.ErrCodeCommandIDRequired: "command_id_required",
		bulkimport.CommandIDField: "X-Command-Id", bulkimport.CodeRequired: "required", bulkimport.CodeTooLong: "too_long",
		bulkimport.CodeInvalid: "invalid", bulkimport.CodeDuplicateInImport: "duplicate_in_import", bulkimport.CodeTooMany: "too_many",
	} {
		require.Equal(t, want, got)
	}
}
