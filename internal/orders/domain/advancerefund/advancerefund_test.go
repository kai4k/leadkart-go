package advancerefund_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund/advancerefundtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

var (
	now    = time.Date(2026, 12, 15, 10, 30, 0, 0, time.UTC)
	paidOn = time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
)

func newID() string { return ids.NewV7().String() }

func member() creditapplication.Author {
	return creditapplication.Author{MembershipID: membership.ID(newID())}
}

func input() advancerefund.NewInput {
	return advancerefund.NewInput{ID: advancerefund.ID(newID()), TenantID: tenant.ID(newID()), NumberSeq: 1, CustomerLeadID: newID(),
		ReceiptID: receipt.ID(newID()), AmountPaise: 4000, Method: payment.MethodNEFT, Reference: "UTR-R1", PaidOn: paidOn, Author: member(), Now: now}
}

func refund(t *testing.T) *advancerefund.Refund {
	t.Helper()
	r, err := advancerefund.New(input())
	require.NoError(t, err)
	return r
}

func TestAdvanceRefund_New(t *testing.T) {
	t.Parallel()
	in := input()
	in.OrderID = newID()
	in.Notes = " cancelled order "
	r, err := advancerefund.New(in)
	require.NoError(t, err)
	require.Equal(t, "RFD-0001", r.Number())
	require.Equal(t, in.ReceiptID, r.ReceiptID())
	require.Equal(t, in.OrderID, r.OrderID())
	require.EqualValues(t, 4000, r.AmountPaise())
	require.Equal(t, "cancelled order", r.Notes())
	require.Equal(t, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), r.PaidOn(), "a calendar date")
	require.Equal(t, in.Author, r.Author())
	require.Empty(t, r.ReversesID())
	require.Equal(t, []advancerefund.Event{advancerefund.Refunded{RefundID: in.ID, TenantID: in.TenantID, CustomerLeadID: in.CustomerLeadID,
		ReceiptID: in.ReceiptID, OrderID: in.OrderID, Number: "RFD-0001", AmountPaise: 4000, Method: payment.MethodNEFT,
		PaidOn: time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), At: now}}, r.PullEvents())

	for name, mutate := range map[string]func(*advancerefund.NewInput){
		"two authors":        func(in *advancerefund.NewInput) { in.Author.OperatorPersonID = newID() },
		"no author":          func(in *advancerefund.NewInput) { in.Author = creditapplication.Author{} },
		"amount 0":           func(in *advancerefund.NewInput) { in.AmountPaise = 0 },
		"no number":          func(in *advancerefund.NewInput) { in.NumberSeq = 0 },
		"no paid_on":         func(in *advancerefund.NewInput) { in.PaidOn = time.Time{} },
		"an unknown method":  func(in *advancerefund.NewInput) { in.Method = "barter" },
		"an order transfer":  func(in *advancerefund.NewInput) { in.Method = payment.MethodOrderTransfer },
		"a receipt not uuid": func(in *advancerefund.NewInput) { in.ReceiptID = "r-1" },
		"an order not uuid":  func(in *advancerefund.NewInput) { in.OrderID = "so-1" },
		"a long reference":   func(in *advancerefund.NewInput) { in.Reference = strings.Repeat("r", 101) },
	} {
		in := input()
		mutate(&in)
		_, err := advancerefund.New(in)
		require.ErrorIs(t, err, advancerefund.ErrInvalid, name)
	}
	in = input()
	in.Method = payment.MethodCheque
	_, err = advancerefund.New(in)
	require.NoError(t, err, "a refund may be paid out by cheque")
	in.Author = creditapplication.Author{OperatorPersonID: newID()}
	_, err = advancerefund.New(in)
	require.NoError(t, err, "an operator's person is an author")
}

// stored is a refund as the repository rehydrates it.
func stored(t *testing.T, reversesID, reversedByID advancerefund.ID) *advancerefund.Refund {
	t.Helper()
	r := refund(t)
	reason, seq := "", int64(1)
	if reversesID != "" {
		reason, seq = "wrong refund", 0
	}
	return advancerefund.UnmarshalFromDB(advancerefund.Snapshot{ID: r.ID(), TenantID: r.TenantID(), NumberSeq: seq, CustomerLeadID: r.CustomerLeadID(),
		ReceiptID: r.ReceiptID(), AmountPaise: 4000, Method: payment.MethodNEFT, Reference: "UTR-R1", PaidOn: paidOn, ReversesID: reversesID,
		Reason: reason, CreatedAt: now, Author: member(), ReversedByID: reversedByID})
}

func TestAdvanceRefund_NewReversal(t *testing.T) {
	t.Parallel()
	author := member()
	newRID := func() advancerefund.ID { return advancerefund.ID(newID()) }

	_, err := advancerefund.NewReversal(stored(t, newRID(), ""), "undo", author, now, now, newRID())
	require.ErrorIs(t, err, advancerefund.ErrNotReversible, "a reversal is never reversed")
	_, err = advancerefund.NewReversal(stored(t, "", newRID()), "undo", author, now, now, newRID())
	require.ErrorIs(t, err, advancerefund.ErrAlreadyReversed)
	_, err = advancerefund.NewReversal(nil, "undo", author, now, now, newRID())
	require.ErrorIs(t, err, advancerefund.ErrInvalid)

	of := stored(t, "", "")
	for name, reason := range map[string]string{"blank": "  \t", "empty": "", "too long": strings.Repeat("é", 501)} {
		_, err = advancerefund.NewReversal(of, reason, author, now, now, newRID())
		require.ErrorIs(t, err, advancerefund.ErrInvalid, name)
	}
	_, err = advancerefund.NewReversal(of, "undo", creditapplication.Author{}, now, now, newRID())
	require.ErrorIs(t, err, advancerefund.ErrInvalid, "no author")
	_, err = advancerefund.NewReversal(of, "undo", author, now, now, "r-1")
	require.ErrorIs(t, err, advancerefund.ErrInvalid, "an id that is no uuid")
	_, err = advancerefund.NewReversal(of, "undo", author, time.Time{}, now, newRID())
	require.ErrorIs(t, err, advancerefund.ErrInvalid, "no date")
	_, err = advancerefund.NewReversal(of, "undo", author, paidOn.AddDate(0, 0, -1), now, newRID())
	require.ErrorIs(t, err, advancerefund.ErrInvalid, "before the refund's day")
	_, err = advancerefund.NewReversal(of, "undo", author, paidOn.Add(5*time.Hour), now, newRID())
	require.NoError(t, err, "the refund's own day")

	id := newRID()
	on := time.Date(2026, 12, 16, 23, 30, 0, 0, time.FixedZone("IST", 5*3600+1800))
	at := time.Date(2026, 12, 18, 9, 15, 0, 0, time.UTC)
	r, err := advancerefund.NewReversal(of, " paid to the wrong account ", author, on, at, id)
	require.NoError(t, err)
	require.Equal(t, id, r.ID())
	require.Equal(t, of.ID(), r.ReversesID())
	require.Equal(t, of.ReceiptID(), r.ReceiptID())
	require.Equal(t, of.CustomerLeadID(), r.CustomerLeadID())
	require.Equal(t, of.AmountPaise(), r.AmountPaise())
	require.Equal(t, of.Method(), r.Method())
	require.Equal(t, of.Reference(), r.Reference())
	require.Zero(t, r.NumberSeq(), "a reversal has no number")
	require.Empty(t, r.Number())
	require.Equal(t, "paid to the wrong account", r.Reason())
	require.Equal(t, time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC), r.PaidOn())
	require.Equal(t, at, r.CreatedAt())
	require.Equal(t, author, r.Author())
	require.Equal(t, []advancerefund.Event{advancerefund.Reversed{RefundID: of.ID(), ReversalID: id, TenantID: of.TenantID(),
		CustomerLeadID: of.CustomerLeadID(), ReceiptID: of.ReceiptID(), AmountPaise: of.AmountPaise(), Reason: "paid to the wrong account", By: author, At: at}}, r.PullEvents())
}

// The fake keeps the adapter's contract: one reversal per refund, ReversedByID on read, lists by receipt and order.
func TestFakeRepository_OneReversalPerRefund(t *testing.T) {
	t.Parallel()
	repo := advancerefundtest.NewFakeRepository()
	in := input()
	in.OrderID = newID()
	first, err := advancerefund.New(in)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), first))

	got, err := repo.GetByID(t.Context(), in.TenantID, in.ID)
	require.NoError(t, err)
	r1, err := advancerefund.NewReversal(got, "wrong", member(), now, now, advancerefund.ID(newID()))
	require.NoError(t, err)
	r2, err := advancerefund.NewReversal(got, "wrong again", member(), now, now, advancerefund.ID(newID()))
	require.NoError(t, err, "both read the refund before either reversal was written")
	require.NoError(t, repo.Add(t.Context(), r1))
	require.ErrorIs(t, repo.Add(t.Context(), r2), advancerefund.ErrAlreadyReversed)
	require.Len(t, repo.Rows, 2)
	require.Len(t, repo.Events, 2)

	got, err = repo.GetByID(t.Context(), in.TenantID, in.ID)
	require.NoError(t, err)
	require.Equal(t, r1.ID(), got.ReversedByID())
	byReceipt, err := repo.ListByReceipt(t.Context(), in.TenantID, in.ReceiptID)
	require.NoError(t, err)
	require.Len(t, byReceipt, 2)
	byOrder, err := repo.ListByOrder(t.Context(), in.TenantID, in.OrderID)
	require.NoError(t, err)
	require.Len(t, byOrder, 2)
	_, err = repo.GetByID(t.Context(), tenant.ID(newID()), in.ID)
	require.ErrorIs(t, err, advancerefund.ErrNotFound)
}

// CheckNew is New's refusal with the number aside: a writer runs it before it takes the customer's money lock and the
// RFD number, so a refund its input alone refuses takes neither. It builds nothing.
func TestAdvanceRefund_CheckNewRefusesWhatNewRefuses(t *testing.T) {
	t.Parallel()
	in := input()
	in.NumberSeq = 0
	require.NoError(t, advancerefund.CheckNew(in), "the number is taken last")
	for name, mutate := range map[string]func(*advancerefund.NewInput){
		"order transfer": func(x *advancerefund.NewInput) { x.Method = payment.MethodOrderTransfer },
		"amount 0":       func(x *advancerefund.NewInput) { x.AmountPaise = 0 },
		"no author":      func(x *advancerefund.NewInput) { x.Author = creditapplication.Author{} },
		"no day":         func(x *advancerefund.NewInput) { x.PaidOn = time.Time{} },
	} {
		bad := input()
		mutate(&bad)
		require.ErrorIs(t, advancerefund.CheckNew(bad), advancerefund.ErrInvalid, name)
	}
}

// Final review contract Minor 7: an input refusal names its field (fieldcheck.Error), so the port answers errors[field].
func TestNew_RefusalsNameTheirField(t *testing.T) {
	t.Parallel()
	for field, mutate := range map[string]func(*advancerefund.NewInput){
		"method":       func(in *advancerefund.NewInput) { in.Method = payment.MethodOrderTransfer },
		"amount_paise": func(in *advancerefund.NewInput) { in.AmountPaise = 0 },
	} {
		in := input()
		mutate(&in)
		_, err := advancerefund.New(in)
		require.ErrorIs(t, err, advancerefund.ErrInvalid, field)
		fe, ok := fieldcheck.Of(err)
		require.True(t, ok, "%s: %v", field, err)
		require.Equal(t, field, fe.Field)
	}
}
