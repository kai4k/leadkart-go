package docnumber_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
)

// The purchase lists' search reads a document number as people type it: the printed form, without
// its dash or its leading zeros, any case, or the bare number; another kind's prefix is not a number.
func TestParse(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]int64{
		"PO-0012": 12, "po-0012": 12, "PO12": 12, "0012": 12, "12": 12, "PO-12345": 12345,
		"PB-0012": 0, "PO-": 0, "Sun": 0, "": 0, "PO-0": 0, "1234567890123": 0, "12a": 0,
	} {
		got, ok := docnumber.Parse(docnumber.KindPurchaseOrder, text)
		require.Equal(t, want != 0, ok, text)
		require.Equal(t, want, got, text)
	}
	got, ok := docnumber.Parse(docnumber.KindGoodsReceipt, "grn-7")
	require.True(t, ok)
	require.EqualValues(t, 7, got)
}

func TestFormat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind docnumber.Kind
		seq  int64
		want string
	}{
		{docnumber.KindPurchaseOrder, 42, "PO-0042"},
		{docnumber.KindGoodsReceipt, 1, "GRN-0001"},
		{docnumber.KindBill, 12345, "PB-12345"},
		{docnumber.KindPayment, 7, "PAY-0007"},
		{docnumber.KindDebitNote, 3, "DN-0003"},
		{docnumber.KindJobWork, 9, "JW-0009"},
	} {
		require.Equal(t, tc.want, docnumber.Format(tc.kind, tc.seq))
	}
}

func TestKind(t *testing.T) {
	t.Parallel()
	require.True(t, docnumber.KindBill.IsValid())
	require.False(t, docnumber.Kind("invoice").IsValid())
	require.Empty(t, docnumber.Kind("invoice").Prefix())
}
