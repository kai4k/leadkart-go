package documentnumber_test

import (
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestFormat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind documentnumber.Kind
		seq  int64
		want string
	}{
		{documentnumber.KindQuotation, 935, "QT-0935"},
		{documentnumber.KindSalesOrder, 1042, "SO-1042"},
		{documentnumber.KindSalesOrder, 1, "SO-0001"},
		{documentnumber.KindWriteOff, 1, "WO-0001"},
		{documentnumber.KindDepositSlip, 7, "DS-0007"},
		{documentnumber.KindQuotation, 123456, "QT-123456"}, // wider, never truncated or colliding
	} {
		require.Equal(t, tc.want, documentnumber.Format(tc.kind, tc.seq))
	}
}

func TestKind(t *testing.T) {
	t.Parallel()
	require.True(t, documentnumber.KindQuotation.IsValid())
	require.True(t, documentnumber.KindSalesOrder.IsValid())
	require.False(t, documentnumber.Kind("invoice").IsValid())
	require.Empty(t, documentnumber.Kind("invoice").Prefix())
}

func TestFormat_ReceiptAndRefund(t *testing.T) {
	t.Parallel()
	require.Equal(t, "RCT-0007", documentnumber.Format(documentnumber.KindReceipt, 7))
	require.Equal(t, "RFD-0001", documentnumber.Format(documentnumber.KindRefund, 1))
	require.True(t, documentnumber.KindReceipt.IsValid())
	require.True(t, documentnumber.KindRefund.IsValid())
	require.Equal(t, "receipt", documentnumber.KindReceipt.String())
	require.Equal(t, "refund", documentnumber.KindRefund.String())
}

func TestParse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text string
		seq  int64
		ok   bool
	}{
		{"SO-1042", 1042, true}, {"so-0042", 42, true}, {" 1042 ", 1042, true}, {"SO1042", 1042, true},
		{"", 0, false}, {"SO-", 0, false}, {"QT-1", 0, false}, {"SO-0", 0, false}, {"+5", 0, false}, {"1234567890123", 0, false},
	} {
		seq, ok := documentnumber.Parse(documentnumber.KindSalesOrder, tc.text)
		if seq != tc.seq || ok != tc.ok {
			t.Errorf("Parse(%q) = %d, %v; want %d, %v", tc.text, seq, ok, tc.seq, tc.ok)
		}
	}
}
