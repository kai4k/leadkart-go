package writeoff_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

func input() writeoff.NewInput {
	return writeoff.NewInput{
		ID: "w-1", TenantID: "t-1", OrderID: "o-1", InvoiceID: "i-1", NumberSeq: 1,
		AmountPaise: 4500, Reason: "  short payment  ", IssuedBy: "acc", IssuedAt: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC),
	}
}

func TestNew(t *testing.T) {
	t.Parallel()
	w, err := writeoff.New(input())
	require.NoError(t, err)
	require.Equal(t, "short payment", w.Reason())
	require.Len(t, w.PullEvents(), 1)

	for name, edit := range map[string]func(*writeoff.NewInput){
		"zero amount":     func(in *writeoff.NewInput) { in.AmountPaise = 0 },
		"blank reason":    func(in *writeoff.NewInput) { in.Reason = " " },
		"short reason":    func(in *writeoff.NewInput) { in.Reason = "  round off " }, // 9 runes: the request's rule too (APR-M1)
		"too long reason": func(in *writeoff.NewInput) { in.Reason = strings.Repeat("x", writeoff.MaxReasonChars+1) },
		"no number":       func(in *writeoff.NewInput) { in.NumberSeq = 0 },
		"no invoice":      func(in *writeoff.NewInput) { in.InvoiceID = "" },
	} {
		in := input()
		edit(&in)
		_, err := writeoff.New(in)
		require.ErrorIs(t, err, writeoff.ErrInvalid, name)
	}
}

func TestCheckCount(t *testing.T) {
	t.Parallel()
	require.NoError(t, writeoff.CheckCount(writeoff.MaxPerInvoice-1))
	require.ErrorIs(t, writeoff.CheckCount(writeoff.MaxPerInvoice), writeoff.ErrTooMany)
}

func TestCheckWithinOutstanding(t *testing.T) {
	t.Parallel()
	require.NoError(t, writeoff.CheckWithinOutstanding(4500, 4500))
	require.ErrorIs(t, writeoff.CheckWithinOutstanding(4500, 4501), writeoff.ErrExceedsOutstanding)
	require.ErrorIs(t, writeoff.CheckWithinOutstanding(0, 1), writeoff.ErrExceedsOutstanding)
	require.ErrorIs(t, writeoff.CheckWithinOutstanding(100, 0), writeoff.ErrInvalid)
}

func TestNewReversal(t *testing.T) {
	t.Parallel()
	of, err := writeoff.New(input())
	require.NoError(t, err)
	at := of.IssuedAt().Add(time.Hour)
	rev, err := writeoff.NewReversal(of, writeoff.ReversalInput{ID: "w-2", NumberSeq: 2, Reason: "  posted on the wrong bill ", By: "boss", At: at})
	require.NoError(t, err)
	require.Equal(t, of.ID(), rev.ReversesID())
	require.Equal(t, of.AmountPaise(), rev.AmountPaise())
	require.Equal(t, of.InvoiceID(), rev.InvoiceID())
	require.Equal(t, "posted on the wrong bill", rev.Reason())
	require.Equal(t, []writeoff.Event{writeoff.ReversedEvent{
		WriteOffID: of.ID(), ReversalID: "w-2", TenantID: "t-1", OrderID: "o-1", InvoiceID: "i-1",
		NumberSeq: 2, AmountPaise: 4500, Reason: "posted on the wrong bill", By: "boss", At: at,
	}}, rev.PullEvents())

	good := writeoff.ReversalInput{ID: "w-3", NumberSeq: 3, Reason: "posted on the wrong bill", By: "boss", At: at}
	_, err = writeoff.NewReversal(rev, good)
	require.ErrorIs(t, err, writeoff.ErrNotReversible)
	_, err = writeoff.NewReversal(writeoff.UnmarshalFromDB(writeoff.Snapshot{ID: "w-1", ReversedByID: "w-2"}), good)
	require.ErrorIs(t, err, writeoff.ErrAlreadyReversed)
	short := good
	short.Reason = "oops"
	_, err = writeoff.NewReversal(of, short)
	require.ErrorIs(t, err, writeoff.ErrInvalid)
}
