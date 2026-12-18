//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.

package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// receiptIDsToEnd pages a receipts read to its end as a client does: the next page stands on the last row of a full page, and on the key the
// read stopped at when it spent its scan budget before the page filled (a short page, even an empty one, that is not the end). It answers
// the receipts' ids in the order read.
func receiptIDsToEnd(t *testing.T, reader *adapters.ReceiptReader, tid string, f query.ReceiptFilter, sort listquery.Sort, page int) []string {
	t.Helper()
	next := func(r query.ReceiptRow) pagination.Cursor {
		if sort.Key == "amount" {
			amount := r.AmountPaise
			return pagination.Cursor{ID: r.ID, Num: &amount}
		}
		return pagination.Cursor{ID: r.ID, SortValue: r.ReceivedOn}
	}
	var got []string
	cursor := pagination.Cursor{}
	for range 10_000 {
		scan, err := reader.ListReceiptsPage(t.Context(), tenant.ID(tid), f, sort, cursor, page)
		require.NoError(t, err)
		for _, r := range scan.Rows {
			got = append(got, r.ID)
		}
		switch {
		case len(scan.Rows) >= page:
			cursor = next(scan.Rows[len(scan.Rows)-1])
		case scan.Resume != nil:
			cursor = next(*scan.Resume)
		default:
			return got
		}
	}
	require.FailNow(t, "the read never reached the end of its index")
	return nil
}
