package jobwork_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
)

var now = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func challan(t *testing.T) *jobwork.Challan {
	t.Helper()
	c, err := jobwork.New(jobwork.NewInput{ID: jobwork.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()), NumberSeq: 1,
		Actor: memberid.ID(ids.NewV7().String()), JobWorkerID: ids.NewV7().String(), ChallanDate: now, Purpose: "packing of batch 77",
		Lines: []jobwork.LineInput{
			{MaterialID: ids.NewV7().String(), UQC: "NOS", QtySent: 1000, ValuePaise: 20000},
			{MaterialID: ids.NewV7().String(), UQC: "KGS", QtySent: 50, ValuePaise: 10000},
		}, Now: now})
	require.NoError(t, err)
	return c
}

func TestNew(t *testing.T) {
	t.Parallel()
	c := challan(t)
	require.Equal(t, jobwork.StateOpen, c.State())
	require.EqualValues(t, 30000, c.TotalValue())
	require.Equal(t, now.AddDate(1, 0, 0), c.ReturnDueOn(), "inputs are due back within a year")
	require.EqualValues(t, 1000, c.Lines()[0].Balance())
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	m := ids.NewV7().String()
	in := jobwork.NewInput{ID: jobwork.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()), NumberSeq: 1,
		Actor: memberid.ID(ids.NewV7().String()), JobWorkerID: ids.NewV7().String(), ChallanDate: now, Now: now}
	_, err := jobwork.New(in)
	require.ErrorIs(t, err, jobwork.ErrInvalid, "no lines")
	in.Lines = []jobwork.LineInput{{MaterialID: m, UQC: "NOS", QtySent: 1}, {MaterialID: m, UQC: "NOS", QtySent: 2}}
	_, err = jobwork.New(in)
	require.ErrorIs(t, err, jobwork.ErrInvalid, "one material twice")
	in.Lines = []jobwork.LineInput{{MaterialID: m, UQC: "", QtySent: 1}}
	_, err = jobwork.New(in)
	require.ErrorIs(t, err, jobwork.ErrInvalid, "a unit of quantity is required for ITC-04")
}

func TestReceiveBack_BalanceAndClose(t *testing.T) {
	t.Parallel()
	c := challan(t)
	c.PullEvents()
	err := c.ReceiveBack(jobwork.ReceiptInput{ReceivedOn: now, ChallanRef: "JWC-1", FGDescription: "Tab X 10s", FGQty: 900,
		Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 100, QtyConsumed: 880}}}, now)
	require.NoError(t, err)
	require.EqualValues(t, 20, c.Lines()[0].Balance())
	require.Equal(t, jobwork.StateOpen, c.State(), "line 2 is still with the job worker")
	require.Len(t, c.Receipts(), 1)
	require.Equal(t, 1, c.Receipts()[0].ReceiptNo)

	require.ErrorIs(t, c.ReceiveBack(jobwork.ReceiptInput{ReceivedOn: now, Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 21}}}, now), jobwork.ErrOverReceived)
	require.EqualValues(t, 20, c.Lines()[0].Balance(), "a refused receipt changes nothing")

	require.NoError(t, c.ReceiveBack(jobwork.ReceiptInput{ReceivedOn: now, Lines: []jobwork.ReceiptLine{
		{LineNo: 1, QtyReturned: 20}, {LineNo: 2, QtyConsumed: 50}}}, now))
	require.Equal(t, jobwork.StateClosed, c.State())
	require.ErrorIs(t, c.ReceiveBack(jobwork.ReceiptInput{ReceivedOn: now, Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 1}}}, now), jobwork.ErrClosed)
	require.Len(t, c.PullEvents(), 2)
}

func TestReceiveBack_Refusals(t *testing.T) {
	t.Parallel()
	c := challan(t)
	for name, in := range map[string]jobwork.ReceiptInput{
		"no lines":        {ReceivedOn: now},
		"unknown line":    {ReceivedOn: now, Lines: []jobwork.ReceiptLine{{LineNo: 3, QtyReturned: 1}}},
		"nothing on line": {ReceivedOn: now, Lines: []jobwork.ReceiptLine{{LineNo: 1}}},
		"negative":        {ReceivedOn: now, Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: -1, QtyConsumed: 5}}},
		"no date":         {Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 1}}},
	} {
		require.ErrorIs(t, c.ReceiveBack(in, now), jobwork.ErrInvalid, name)
	}
}

// A year that holds a 29 February is 366 days: the due date is the same calendar day a year on.
func TestReturnDueOn_IsACalendarYear(t *testing.T) {
	t.Parallel()
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	require.Equal(t, day(2028, time.March, 1), jobwork.ReturnDueOn(day(2027, time.March, 1)))
	// LastSentDueBy is its inverse on every day, leap days included
	for on := day(2027, time.January, 1); on.Before(day(2030, time.January, 1)); on = on.AddDate(0, 0, 1) {
		last := jobwork.LastSentDueBy(on)
		require.False(t, jobwork.ReturnDueOn(last).After(on), "sent %s is due by %s", last, on)
		require.True(t, jobwork.ReturnDueOn(last.AddDate(0, 0, 1)).After(on), "sent after %s is not yet due on %s", last, on)
	}
}
