package docnumber_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
)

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
