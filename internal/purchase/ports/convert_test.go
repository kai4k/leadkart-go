package ports

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// Review m2: an opening payable has no LeadKart number, so its payables row answers an empty `number` (a
// bill its BILL- number); the old books' number travels as `invoice_no`.
func TestPayableRowDto_AnOpeningPayableHasNoNumber(t *testing.T) {
	t.Parallel()
	opening := payableRowDto(query.PayableRow{Kind: query.PayableOpeningBill, InvoiceNo: "OLD-7"})
	require.Empty(t, opening.Number)
	require.Equal(t, "OLD-7", opening.InvoiceNo)
	bill := payableRowDto(query.PayableRow{Kind: query.PayableBill, Number: 7})
	require.NotEmpty(t, bill.Number)
}
