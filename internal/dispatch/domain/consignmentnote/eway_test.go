package consignmentnote_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

func TestEwayBill_RecordAndGate(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	by := memberid.ID(uuid.NewString())
	bill := consignmentnote.EwayBill{Number: "1234 5678 9012", Date: day, ValidUntil: day, VehicleNumber: "mh 12 ab 1234"}
	note := func(status consignmentnote.Status, value int64, invoice string) *consignmentnote.ConsignmentNote {
		return consignmentnote.UnmarshalFromDB(consignmentnote.Snapshot{Status: status, InvoiceNumber: invoice, EwayValuePaise: value})
	}

	require.NoError(t, note(consignmentnote.StatusPending, 0, "").CheckEway(false))
	require.ErrorIs(t, note(consignmentnote.StatusPending, 0, "").CheckEway(true), consignmentnote.ErrInvoicePending)
	require.NoError(t, note(consignmentnote.StatusPending, consignmentnote.EwayThresholdPaise, "INV-1").CheckEway(true), "₹50,000 is not over")
	over := note(consignmentnote.StatusPending, consignmentnote.EwayThresholdPaise+1, "INV-1")
	require.ErrorIs(t, over.CheckEway(true), consignmentnote.ErrEwayBillRequired)

	require.NoError(t, over.RecordEwayBill(bill, by, day))
	require.NoError(t, over.CheckEway(true))
	require.False(t, over.EwayNeeded())
	require.Equal(t, "123456789012", over.EwayBill().Number)
	require.Equal(t, "MH12AB1234", over.EwayBill().VehicleNumber)

	for _, bad := range []consignmentnote.EwayBill{
		{Number: "123", Date: day, ValidUntil: day},
		{Number: bill.Number, Date: day},
		{Number: bill.Number, Date: day, ValidUntil: day.AddDate(0, 0, -1)},
		{Number: bill.Number, Date: day, ValidUntil: day, TransporterID: "short"},
		{Number: bill.Number, Date: day.AddDate(0, 0, 1), ValidUntil: day.AddDate(0, 0, 2)},
		{Number: bill.Number, Date: day.AddDate(0, 0, -3), ValidUntil: day.AddDate(0, 0, -1)},
	} {
		require.ErrorIs(t, over.RecordEwayBill(bad, by, day), consignmentnote.ErrInvalid, "%+v", bad)
	}
	require.ErrorIs(t, note(consignmentnote.StatusDelivered, 0, "").RecordEwayBill(bill, by, day), consignmentnote.ErrNoteClosed)
}
