package documentnumber_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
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
		{documentnumber.KindReceipt, 7, "RCT-0007"},
		{documentnumber.KindRefund, 1, "RFD-0001"},
		{documentnumber.KindQuotation, 123456, "QT-123456"}, // wider, never truncated or colliding
	} {
		require.Equal(t, tc.want, documentnumber.Format(tc.kind, tc.seq))
	}
}

func TestKind(t *testing.T) {
	t.Parallel()
	for _, k := range []documentnumber.Kind{
		documentnumber.KindQuotation, documentnumber.KindSalesOrder, documentnumber.KindWriteOff,
		documentnumber.KindDepositSlip, documentnumber.KindReceipt, documentnumber.KindRefund,
	} {
		require.True(t, k.IsValid(), k)
		require.NotEmpty(t, k.Prefix(), k)
		require.True(t, strings.HasPrefix(documentnumber.Format(k, 1), k.Prefix()+"-"), k)
	}
	require.False(t, documentnumber.Kind("invoice").IsValid())
	require.Empty(t, documentnumber.Kind("invoice").Prefix())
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
