package bulkimport_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// The Open bills sheet's Entry cell is read once for both twins (workbook v1 §Open bills): Bill (also an
// empty cell), Opening difference, On-account receipt and On-account payment, in any case or spacing.
func TestOpeningEntryOf(t *testing.T) {
	t.Parallel()
	for cell, want := range map[string]bulkimport.OpeningEntry{
		"":                   bulkimport.EntryBill,
		"Bill":               bulkimport.EntryBill,
		"opening difference": bulkimport.EntryDifference,
		"Opening Difference": bulkimport.EntryDifference,
		"On-account receipt": bulkimport.EntryOnAccountReceipt,
		"on account receipt": bulkimport.EntryOnAccountReceipt,
		"On-account payment": bulkimport.EntryOnAccountPayment,
		"ONACCOUNTPAYMENT":   bulkimport.EntryOnAccountPayment,
	} {
		got, ok := bulkimport.OpeningEntryOf(cell)
		require.True(t, ok, cell)
		require.Equal(t, want, got, cell)
	}
	for _, cell := range []string{"Credit note", "Opening diff", "On-account", "Receipt"} {
		_, ok := bulkimport.OpeningEntryOf(cell)
		require.False(t, ok, cell)
	}
}
