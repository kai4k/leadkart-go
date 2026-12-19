package documentnumber_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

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
