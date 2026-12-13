package ports

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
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

// X4E-5: a pending document is stalled once Inventory has not answered for the saga's five minutes, derived from the
// clock; a settled one never is, and only a failed document carries its failure.
func TestSagaRows_StalledIsDerivedFromTheClockAndFailureOnlyWhenFailed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	asked := now.Add(-messaging.SagaStallAfter)

	pending := receiptRowDto(now)(query.ReceiptRow{Status: "pending", RequestedAt: asked})
	require.True(t, pending.Stalled, "five minutes without an answer is stalled")
	require.Nil(t, pending.Failure)
	require.False(t, receiptRowDto(now)(query.ReceiptRow{Status: "pending", RequestedAt: asked.Add(time.Second)}).Stalled)
	require.False(t, receiptRowDto(now)(query.ReceiptRow{Status: "received", RequestedAt: asked}).Stalled, "a settled receipt is never stalled")

	failed := receiptRowDto(now)(query.ReceiptRow{Status: "failed", RequestedAt: asked, FailedAt: now,
		Failure: goodsreceipt.Failure{Code: goodsreceipt.FailureInvalidBatch, LineNo: 2, Field: "manufacturer_name", FieldCode: "required"}})
	require.False(t, failed.Stalled)
	require.Equal(t, &ReceiptFailureDto{Code: "invalid_batch", LineNo: 2, Field: "manufacturer_name", FieldCode: "required", FailedAt: now}, failed.Failure)

	note := debitNoteRowDto(now)(query.DebitNoteRow{Status: "failed", FailedAt: now, Failure: debitnote.Failure{Code: debitnote.FailureNotQuarantined, BatchID: "b1"}})
	require.Equal(t, &DebitNoteFailureDto{Code: "not_quarantined", BatchID: "b1", FailedAt: now}, note.Failure)
	require.True(t, debitNoteRowDto(now)(query.DebitNoteRow{Status: "pending", RequestedAt: asked}).Stalled)
}
