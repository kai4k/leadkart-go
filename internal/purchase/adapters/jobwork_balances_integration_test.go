//go:build integration

// arch-test:no-timeout-needed — same rationale as money_lock_integration_test.go: go test's -timeout plus t.Context().
package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
)

// Lost quantity is no longer with the job worker.
func TestJobworkBalances_CountLostQuantity(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	c := b.challan(b.supplier, 1, listDay(1))
	repo := adapters.NewJobWorkRepository(purchasePool(t), b.tx)
	require.NoError(t, repo.UpdateByID(t.Context(), b.tid, c.ID(), func(c *jobwork.Challan) (bool, error) {
		return true, c.ReceiveBack(jobwork.ReceiptInput{ChallanRef: "JW-1", FGDescription: "cartons", NatureOfJobWork: "printing",
			ReceivedOn: listDay(2), ChallanDate: listDay(2), Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 2, QtyLost: 3}}}, creditNow())
	}))

	rows, err := adapters.JobWorkReader{Reader: b.reader}.Balances(t.Context(), b.tid, "", 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.EqualValues(t, 3, rows[0].QtyLost)
	assert.EqualValues(t, 5, rows[0].Balance)
}
