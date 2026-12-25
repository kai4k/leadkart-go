package receipt_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
)

var now = time.Date(2026, 12, 15, 10, 30, 0, 0, time.UTC)

func newID() string { return ids.NewV7().String() }

// actor is the membership a cancel moves the receipt's order with (an operator's session membership included).
var actor = memberid.ID(newID())

func member() creditapplication.Author {
	return creditapplication.Author{MembershipID: memberid.ID(newID())}
}

func input() receipt.NewInput {
	return receipt.NewInput{ID: receipt.ID(newID()), TenantID: tenancy.ID(newID()), NumberSeq: 7, CustomerLeadID: newID(),
		AmountPaise: 10000, Method: payment.MethodUPI, Reference: "UTR-1", ReceivedOn: time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC),
		By: memberid.ID(newID()), Now: now}
}

func mustNew(t *testing.T, mutate func(*receipt.NewInput)) *receipt.Receipt {
	t.Helper()
	in := input()
	if mutate != nil {
		mutate(&in)
	}
	r, err := receipt.New(in)
	require.NoError(t, err)
	return r
}

func token(t *testing.T) *receipt.Receipt {
	t.Helper()
	return mustNew(t, func(in *receipt.NewInput) { in.OrderID = newID() })
}

func held(t *testing.T) *receipt.Receipt {
	t.Helper()
	r := token(t)
	require.True(t, r.HoldEarmark(now))
	return r
}

func TestReceipt_NewKeepsTheRestOnAccount(t *testing.T) {
	t.Parallel()
	in := input()
	in.AppliedPaise = 6000
	in.Reference, in.Notes = "  UTR-1 ", " advance "
	r, err := receipt.New(in)
	require.NoError(t, err)
	require.EqualValues(t, 4000, r.OnAccountPaise())
	require.Zero(t, r.RefundedPaise())
	require.Equal(t, "RCT-0007", r.Number())
	require.Equal(t, "UTR-1", r.Reference())
	require.Equal(t, "advance", r.Notes())
	require.Equal(t, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), r.ReceivedOn(), "a calendar date")
	require.Equal(t, receipt.EarmarkNone, r.Earmark())
	require.False(t, r.IsCancelled())
	evs := r.PullEvents()
	require.Equal(t, []receipt.Event{receipt.Recorded{ReceiptID: in.ID, TenantID: in.TenantID, Number: "RCT-0007", CustomerLeadID: in.CustomerLeadID,
		AmountPaise: 10000, OnAccountPaise: 4000, By: creditapplication.Author{MembershipID: in.By}, At: now,
		ReceivedOn: time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)}}, evs)
	require.Empty(t, r.PullEvents(), "drained")

	for name, mutate := range map[string]func(*receipt.NewInput){
		"applied above the amount": func(in *receipt.NewInput) { in.AppliedPaise = 10001 },
		"applied below zero":       func(in *receipt.NewInput) { in.AppliedPaise = -1 },
		"amount 0":                 func(in *receipt.NewInput) { in.AmountPaise = 0 },
		"no number":                func(in *receipt.NewInput) { in.NumberSeq = 0 },
		"no received_on":           func(in *receipt.NewInput) { in.ReceivedOn = time.Time{} },
		"no now":                   func(in *receipt.NewInput) { in.Now = time.Time{} },
		"a customer not uuid":      func(in *receipt.NewInput) { in.CustomerLeadID = "c-1" },
		"no author":                func(in *receipt.NewInput) { in.By = "" },
		"an unknown method":        func(in *receipt.NewInput) { in.Method = "barter" },
		"a long reference":         func(in *receipt.NewInput) { in.Reference = strings.Repeat("r", 101) },
		"an order not uuid":        func(in *receipt.NewInput) { in.OrderID = "so-1" },
	} {
		in := input()
		mutate(&in)
		_, err := receipt.New(in)
		require.ErrorIs(t, err, receipt.ErrInvalid, name)
	}
}

func TestReceipt_TokenIsPendingAndWhole(t *testing.T) {
	t.Parallel()
	in := input()
	in.OrderID = newID()
	r, err := receipt.New(in)
	require.NoError(t, err)
	require.Equal(t, receipt.EarmarkPending, r.Earmark())
	require.Equal(t, in.OrderID, r.OrderID())
	require.EqualValues(t, 10000, r.OnAccountPaise())
	ev := r.PullEvents()[0].(receipt.Recorded)
	require.Equal(t, in.OrderID, ev.OrderID)

	in.AppliedPaise = 1
	_, err = receipt.New(in)
	require.ErrorIs(t, err, receipt.ErrEarmarkTakesNoApplications)
}

func TestReceipt_EarmarkMoves(t *testing.T) {
	t.Parallel()
	later := now.Add(time.Hour)
	for _, tc := range []struct {
		name  string
		setup func(*receipt.Receipt)
		move  func(*receipt.Receipt) bool
		want  receipt.Earmark
		moved bool
	}{
		{"pending to held", func(*receipt.Receipt) {}, func(r *receipt.Receipt) bool { return r.HoldEarmark(later) }, receipt.EarmarkHeld, true},
		{"pending to released", func(*receipt.Receipt) {},
			func(r *receipt.Receipt) bool { return release(r, receipt.ReleaseTokenAlreadyRecorded, later) },
			receipt.EarmarkReleased, true},
		{"held to released", func(r *receipt.Receipt) { r.HoldEarmark(now) },
			func(r *receipt.Receipt) bool { return release(r, receipt.ReleaseOrderCancelled, later) }, receipt.EarmarkReleased, true},
		{"held to applied", func(r *receipt.Receipt) { r.HoldEarmark(now) },
			func(r *receipt.Receipt) bool { _, ok := r.ApplyEarmark(100, later); return ok }, receipt.EarmarkApplied, true},
		{"held does not hold again", func(r *receipt.Receipt) { r.HoldEarmark(now) },
			func(r *receipt.Receipt) bool { return r.HoldEarmark(later) }, receipt.EarmarkHeld, false},
		{"pending is not applied", func(*receipt.Receipt) {},
			func(r *receipt.Receipt) bool { _, ok := r.ApplyEarmark(100, later); return ok }, receipt.EarmarkPending, false},
		{"a reason outside the set releases nothing", func(*receipt.Receipt) {},
			func(r *receipt.Receipt) bool { return release(r, "because", later) }, receipt.EarmarkPending, false},
		{"applied does not move", func(r *receipt.Receipt) { r.HoldEarmark(now); r.ApplyEarmark(1, now) },
			func(r *receipt.Receipt) bool {
				return release(r, receipt.ReleaseOrderCancelled, later) || r.HoldEarmark(later)
			},
			receipt.EarmarkApplied, false},
		{"released does not move", func(r *receipt.Receipt) { release(r, receipt.ReleaseOrderCancelled, now) },
			func(r *receipt.Receipt) bool {
				return release(r, receipt.ReleaseReceiptCancelled, later) || r.HoldEarmark(later)
			},
			receipt.EarmarkReleased, false},
		{"a plain receipt has no earmark", nil, nil, receipt.EarmarkNone, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := token(t)
			if tc.setup == nil {
				r = mustNew(t, nil)
				require.False(t, r.HoldEarmark(later))
				require.False(t, release(r, receipt.ReleaseOrderCancelled, later))
				require.Equal(t, tc.want, r.Earmark())
				return
			}
			tc.setup(r)
			r.PullEvents()
			v := r.Version()
			require.Equal(t, tc.moved, tc.move(r))
			require.Equal(t, tc.want, r.Earmark())
			if tc.moved {
				require.Equal(t, v+1, r.Version())
				require.Len(t, r.PullEvents(), 1, "one event per fact")
			} else {
				require.Equal(t, v, r.Version())
				require.Empty(t, r.PullEvents())
			}
		})
	}

	r := token(t)
	require.True(t, release(r, receipt.ReleaseOrderNotAwaitingToken, later))
	require.Equal(t, receipt.ReleaseOrderNotAwaitingToken, r.EarmarkReason())
	require.Equal(t, receipt.TokenReleased{ReceiptID: r.ID(), TenantID: r.TenantID(), OrderID: r.OrderID(),
		Reason: receipt.ReleaseOrderNotAwaitingToken, At: later}, r.PullEvents()[1])
}

func TestReceipt_ApplyEarmark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                      string
		owed, wantTaken, wantLeft int64
	}{
		{"owes more than held", 100000, 30000, 0},
		{"owes less than held", 20000, 20000, 10000},
		{"owes a credit", -500, 0, 30000},
		{"owes nothing", 0, 0, 30000},
	} {
		r := mustNew(t, func(in *receipt.NewInput) { in.AmountPaise = 30000; in.OrderID = newID() })
		require.True(t, r.HoldEarmark(now))
		r.PullEvents()
		taken, ok := r.ApplyEarmark(tc.owed, now)
		require.True(t, ok, tc.name)
		require.Equal(t, tc.wantTaken, taken, tc.name)
		require.Equal(t, tc.wantLeft, r.OnAccountPaise(), tc.name)
		require.Equal(t, receipt.EarmarkApplied, r.Earmark())
		require.Equal(t, receipt.TokenApplied{ReceiptID: r.ID(), TenantID: r.TenantID(), OrderID: r.OrderID(), AppliedPaise: tc.wantTaken, At: now}, r.PullEvents()[0])
	}
	r := token(t)
	taken, ok := r.ApplyEarmark(100, now)
	require.False(t, ok)
	require.Zero(t, taken)
	require.EqualValues(t, 10000, r.OnAccountPaise(), "pending: nothing taken")
}

func TestReceipt_PendingOrHeldIsNoSourceAndNoRefund(t *testing.T) {
	t.Parallel()
	for name, r := range map[string]*receipt.Receipt{"pending": token(t), "held": held(t)} {
		require.ErrorIs(t, r.UseCredit(1, now), creditapplication.ErrSourceNotCredit, name)
		require.ErrorIs(t, r.Refund(1, now), creditapplication.ErrSourceNotCredit, name)
		require.EqualValues(t, 10000, r.OnAccountPaise(), name)
		require.Zero(t, r.RefundedPaise(), name)
	}
	// once applied or released the rest is credit again
	a := held(t)
	_, _ = a.ApplyEarmark(4000, now)
	require.NoError(t, a.UseCredit(6000, now))
	rel := token(t)
	release(rel, receipt.ReleaseOrderCancelled, now)
	require.NoError(t, rel.Refund(10000, now))

	c := mustNew(t, nil)
	require.NoError(t, c.Cancel("wrong", member(), actor, receipt.ForOrder{}, now))
	require.ErrorIs(t, c.UseCredit(1, now), creditapplication.ErrSourceNotCredit)
	require.ErrorIs(t, c.Refund(1, now), creditapplication.ErrSourceNotCredit)
}

func TestReceipt_UseAndRestoreCredit(t *testing.T) {
	t.Parallel()
	r := mustNew(t, nil)
	require.ErrorIs(t, r.UseCredit(10001, now), creditapplication.ErrExceedsCredit)
	require.ErrorIs(t, r.UseCredit(0, now), receipt.ErrInvalid)
	require.NoError(t, r.UseCredit(6000, now))
	require.EqualValues(t, 4000, r.OnAccountPaise())
	require.ErrorIs(t, r.RestoreCredit(6001, now), receipt.ErrInvalid, "more than was used")
	require.NoError(t, r.RestoreCredit(6000, now))
	require.EqualValues(t, 10000, r.OnAccountPaise())
	require.Empty(t, r.PullEvents()[1:], "the application is the fact, not the receipt")
}

func TestReceipt_Refund(t *testing.T) {
	t.Parallel()
	r := mustNew(t, func(in *receipt.NewInput) { in.AppliedPaise = 6000 })
	require.ErrorIs(t, r.Refund(4001, now), creditapplication.ErrExceedsCredit)
	require.NoError(t, r.Refund(4000, now))
	require.Zero(t, r.OnAccountPaise())
	require.EqualValues(t, 4000, r.RefundedPaise())
	require.ErrorIs(t, r.Refund(1, now), creditapplication.ErrExceedsCredit)
	require.ErrorIs(t, r.RestoreCredit(6001, now), receipt.ErrInvalid, "never more than was received")
}

func TestReceipt_RestoreRefund(t *testing.T) {
	t.Parallel()
	r := mustNew(t, nil)
	require.NoError(t, r.Refund(2500, now))
	require.ErrorIs(t, r.RestoreRefund(2501, now), receipt.ErrInvalid)
	require.ErrorIs(t, r.RestoreRefund(0, now), receipt.ErrInvalid)
	require.NoError(t, r.RestoreRefund(2500, now))
	require.EqualValues(t, 10000, r.OnAccountPaise())
	require.Zero(t, r.RefundedPaise())
}

func TestReceipt_Cancel(t *testing.T) {
	t.Parallel()
	by := member()

	require.ErrorIs(t, token(t).Cancel("x", by, actor, receipt.ForOrder{}, now), receipt.ErrEarmarkPending)

	ref := mustNew(t, nil)
	require.NoError(t, ref.Refund(1, now))
	require.ErrorIs(t, ref.Cancel("x", by, actor, receipt.ForOrder{}, now), receipt.ErrRefunded)

	part := mustNew(t, func(in *receipt.NewInput) { in.AppliedPaise = 1 })
	require.ErrorIs(t, part.Cancel("x", by, actor, receipt.ForOrder{}, now), receipt.ErrInvalid)

	plain := mustNew(t, nil)
	require.ErrorIs(t, plain.Cancel("  ", by, actor, receipt.ForOrder{}, now), receipt.ErrInvalid, "a reason")
	require.ErrorIs(t, plain.Cancel("x", creditapplication.Author{}, actor, receipt.ForOrder{}, now), receipt.ErrInvalid, "an author")
	require.ErrorIs(t, plain.Cancel(strings.Repeat("é", 501), by, actor, receipt.ForOrder{}, now), receipt.ErrInvalid)
	require.False(t, plain.IsCancelled())
	plain.PullEvents()
	at := now.Add(time.Hour)
	require.NoError(t, plain.Cancel(" entered twice ", by, actor, receipt.ForOrder{}, at))
	require.True(t, plain.IsCancelled())
	require.Equal(t, "entered twice", plain.CancelReason())
	require.Equal(t, by, plain.CancelledBy())
	require.Equal(t, at, *plain.CancelledAt())
	require.Equal(t, []receipt.Event{receipt.Cancelled{ReceiptID: plain.ID(), TenantID: plain.TenantID(), CustomerLeadID: plain.CustomerLeadID(),
		AmountPaise: 10000, Reason: "entered twice", By: by, Actor: actor, At: at}}, plain.PullEvents())
	require.ErrorIs(t, plain.Cancel("again", by, actor, receipt.ForOrder{}, now), receipt.ErrAlreadyCancelled)

	// already cancelled wins over every other refusal
	require.ErrorIs(t, plain.Cancel("", creditapplication.Author{}, actor, receipt.ForOrder{}, now), receipt.ErrAlreadyCancelled)

	h := held(t)
	h.PullEvents()
	hBy := member()
	require.NoError(t, h.Cancel("token entered by mistake", hBy, actor, receipt.ForOrder{}, at))
	require.Equal(t, receipt.EarmarkReleased, h.Earmark())
	require.Equal(t, receipt.ReleaseReceiptCancelled, h.EarmarkReason())
	evs := h.PullEvents()
	require.Len(t, evs, 2)
	require.Equal(t, receipt.TokenReleased{ReceiptID: h.ID(), TenantID: h.TenantID(), OrderID: h.OrderID(),
		Reason: receipt.ReleaseReceiptCancelled, At: at}, evs[0])
	require.Equal(t, receipt.Cancelled{ReceiptID: h.ID(), TenantID: h.TenantID(), CustomerLeadID: h.CustomerLeadID(), OrderID: h.OrderID(),
		AmountPaise: 10000, Reason: "token entered by mistake", By: hBy, Actor: actor, At: at}, evs[1])

	op := mustNew(t, nil)
	require.NoError(t, op.Cancel("staff fix", creditapplication.Author{OperatorPersonID: newID()}, actor, receipt.ForOrder{}, now), "an operator's person")
}

// A cancel carries the person's word to the receipt's order (spec "Cancelling with money on it": nothing is decided
// silently): the choice with the order state it was made on, and for cancel_order the money choice, the refund
// instruction and the money they were shown.
// None of it is receipt state; it travels in [receipt.Cancelled] with the actor the order moves with (an operator's
// session membership, the operator person in the author pair). A choice needs an order, money goes only with
// cancel_order, and the actor is required.
func TestReceipt_CancelCarriesTheChoiceForItsOrder(t *testing.T) {
	t.Parallel()
	person := creditapplication.Author{OperatorPersonID: newID()}
	session := memberid.ID(newID())
	refund := &order.RefundInstruction{Method: "neft", Reference: "UTR-9", RefundedOn: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)}
	want := receipt.ForOrder{Choice: receipt.OrderCancel, Money: order.MoneyRefund, Refund: refund, MoneySeenPaise: 5000, OrderStateSeen: order.StateConfirmed}

	h := held(t)
	h.PullEvents()
	require.NoError(t, h.Cancel("token entered by mistake", person, session, want, now))
	evs := h.PullEvents()
	require.Len(t, evs, 2)
	got, ok := evs[1].(receipt.Cancelled)
	require.True(t, ok)
	require.Equal(t, want, got.ForOrder)
	require.Equal(t, session, got.Actor)
	require.Equal(t, person, got.By)
	require.Equal(t, person, h.CancelledBy(), "the operator person is the author stored")

	for _, c := range []struct {
		name  string
		r     *receipt.Receipt
		f     receipt.ForOrder
		actor memberid.ID
	}{
		{"a choice outside the set", held(t), receipt.ForOrder{Choice: "drop"}, session},
		{"a choice for a receipt of no order", mustNew(t, nil), receipt.ForOrder{Choice: receipt.OrderKeep}, session},
		{"money with keep", held(t), receipt.ForOrder{Choice: receipt.OrderKeep, Money: order.MoneyKeepAsAdvance}, session},
		{"a refund with back to quotation", held(t), receipt.ForOrder{Choice: receipt.OrderBackToQuotation, Refund: refund}, session},
		{"money seen with no choice", held(t), receipt.ForOrder{MoneySeenPaise: 1}, session},
		{"a state seen with no choice", held(t), receipt.ForOrder{OrderStateSeen: order.StateConfirmed}, session},
		{"a state seen outside the set", held(t), receipt.ForOrder{Choice: receipt.OrderKeep, OrderStateSeen: "lost"}, session},
		{"a money choice outside the set", held(t), receipt.ForOrder{Choice: receipt.OrderCancel, Money: "split"}, session},
		{"a refund instruction with keep as advance", held(t), receipt.ForOrder{Choice: receipt.OrderCancel, Money: order.MoneyKeepAsAdvance, Refund: refund}, session},
		{"no actor", held(t), receipt.ForOrder{Choice: receipt.OrderKeep}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			require.ErrorIs(t, c.r.Cancel("x", person, c.actor, c.f, now), receipt.ErrInvalid)
			require.False(t, c.r.IsCancelled(), "a refused cancel changes nothing")
			require.NotEqual(t, receipt.EarmarkReleased, c.r.Earmark())
		})
	}
}

func TestReceipt_ChequeGoesToTheRegister(t *testing.T) {
	t.Parallel()
	in := input()
	in.Method = payment.MethodCheque
	_, err := receipt.New(in)
	require.ErrorIs(t, err, receipt.ErrChequeUseRegister)
	in.Method = payment.MethodOrderTransfer
	_, err = receipt.New(in)
	require.ErrorIs(t, err, receipt.ErrTransferBySettlementOnly)
	for _, m := range []payment.Method{payment.MethodUPI, payment.MethodNEFT, payment.MethodRTGS, payment.MethodIMPS, payment.MethodCash, payment.MethodCardOffline} {
		in.Method = m
		_, err = receipt.New(in)
		require.NoError(t, err, m)
	}
}

func TestReceipt_NewTransfer(t *testing.T) {
	t.Parallel()
	in := receipt.TransferInput{ID: receipt.ID(newID()), TenantID: tenancy.ID(newID()), NumberSeq: 12, CustomerLeadID: newID(),
		FromOrderID: newID(), OrderNumber: "SO-0042", AmountPaise: 5000, ReceivedOn: now, By: memberid.ID(newID()), Now: now}
	r, err := receipt.NewTransfer(in)
	require.NoError(t, err)
	require.Equal(t, payment.MethodOrderTransfer, r.Method())
	require.Equal(t, "SO-0042", r.Reference())
	require.Equal(t, in.FromOrderID, r.FromOrderID())
	require.Equal(t, receipt.EarmarkNone, r.Earmark())
	require.Empty(t, r.OrderID())
	require.EqualValues(t, 5000, r.OnAccountPaise())
	require.Equal(t, "RCT-0012", r.Number())
	require.Equal(t, []receipt.Event{receipt.Recorded{ReceiptID: in.ID, TenantID: in.TenantID, Number: "RCT-0012", CustomerLeadID: in.CustomerLeadID,
		AmountPaise: 5000, OnAccountPaise: 5000, FromOrderID: in.FromOrderID, By: creditapplication.Author{MembershipID: in.By}, At: now,
		ReceivedOn: r.ReceivedOn()}}, r.PullEvents())

	for name, mutate := range map[string]func(*receipt.TransferInput){
		"no source order": func(in *receipt.TransferInput) { in.FromOrderID = "" },
		"no order number": func(in *receipt.TransferInput) { in.OrderNumber = " " },
		"amount 0":        func(in *receipt.TransferInput) { in.AmountPaise = 0 },
	} {
		bad := in
		mutate(&bad)
		_, err := receipt.NewTransfer(bad)
		require.ErrorIs(t, err, receipt.ErrInvalid, name)
	}
}

// An order_transfer receipt (a cancelled order's money kept as an advance) is cancelled only to undo a cheque of its
// order the bank returned after the settlement (T10 ruling, the late bounce): with none returned since, the cancel
// would take the advance away while the order's transfer_out stands, so it is refused. Any other receipt has no such
// rule.
func TestReceipt_CheckTransferCancel(t *testing.T) {
	t.Parallel()
	transfer, err := receipt.NewTransfer(receipt.TransferInput{ID: receipt.ID(newID()), TenantID: tenancy.ID(newID()), NumberSeq: 12,
		CustomerLeadID: newID(), FromOrderID: newID(), OrderNumber: "SO-0042", AmountPaise: 5000, ReceivedOn: now, By: memberid.ID(newID()), Now: now})
	require.NoError(t, err)
	require.ErrorIs(t, transfer.CheckTransferCancel(0), receipt.ErrTransferNotReturned)
	require.NoError(t, transfer.CheckTransferCancel(2000), "a cheque came back: the person undoes the transfer")
	require.NoError(t, mustNew(t, nil).CheckTransferCancel(0), "not a transfer")
}

func TestFakeRepository_ReferencesAndEarmarks(t *testing.T) {
	t.Parallel()
	repo := receipttest.NewFakeRepository()
	order := newID()
	tid := tenancy.ID(newID())
	mk := func(ref string, orderID string, seq int64) *receipt.Receipt {
		return mustNew(t, func(in *receipt.NewInput) {
			in.TenantID, in.Reference, in.OrderID, in.NumberSeq = tid, ref, orderID, seq
		})
	}
	a, b := mk("UTR-9", order, 1), mk("UTR-10", order, 2)
	require.NoError(t, repo.Add(t.Context(), a))
	require.NoError(t, repo.Add(t.Context(), b))
	require.ErrorIs(t, repo.Add(t.Context(), mk("UTR-9", "", 3)), receipt.ErrDuplicateReference)
	require.NoError(t, repo.Add(t.Context(), mk("", "", 4)), "an empty reference repeats")
	require.Error(t, repo.Add(t.Context(), a), "a duplicate id is refused")
	require.Len(t, repo.Events, 3)

	got, err := repo.ListEarmarkedByOrder(t.Context(), tid, order)
	require.NoError(t, err)
	require.ElementsMatch(t, []receipt.ID{a.ID(), b.ID()}, got)
	held, err := repo.GetHeldPaiseOfOrder(t.Context(), tid, order)
	require.NoError(t, err)
	require.Zero(t, held, "pending is not held")

	require.NoError(t, repo.UpdateByID(t.Context(), tid, a.ID(), func(r *receipt.Receipt) (bool, error) { return r.HoldEarmark(now), nil }))
	held, _ = repo.GetHeldPaiseOfOrder(t.Context(), tid, order)
	require.EqualValues(t, 10000, held)
	require.NoError(t, repo.UpdateByID(t.Context(), tid, b.ID(), func(r *receipt.Receipt) (bool, error) {
		return release(r, receipt.ReleaseOrderCancelled, now), nil
	}))
	got, _ = repo.ListEarmarkedByOrder(t.Context(), tid, order)
	require.Equal(t, []receipt.ID{a.ID()}, got, "a released receipt is no longer earmarked")

	_, err = repo.GetByID(t.Context(), tenancy.ID(newID()), a.ID())
	require.ErrorIs(t, err, receipt.ErrNotFound)
}

// release is ReleaseEarmark where only the move matters.
func release(r *receipt.Receipt, reason receipt.ReleaseReason, now time.Time) bool {
	moved, _ := r.ReleaseEarmark(reason, now)
	return moved
}

func TestReceipt_ReleaseEarmarkRefusesAnUnknownReason(t *testing.T) {
	t.Parallel()
	r := token(t)
	r.PullEvents()
	v := r.Version()
	moved, err := r.ReleaseEarmark("because", now)
	require.ErrorIs(t, err, receipt.ErrInvalid)
	require.False(t, moved)
	require.Equal(t, receipt.EarmarkPending, r.Earmark())
	require.Equal(t, v, r.Version())
	require.Empty(t, r.PullEvents())
	moved, err = r.ReleaseEarmark(receipt.ReleaseOrderCancelled, now)
	require.NoError(t, err)
	require.True(t, moved)
	moved, err = r.ReleaseEarmark(receipt.ReleaseOrderCancelled, now)
	require.NoError(t, err, "already released is no error")
	require.False(t, moved)
}

func TestReceipt_ApplyEarmarkOfAPlainReceiptMovesNothing(t *testing.T) {
	t.Parallel()
	r := mustNew(t, nil)
	r.PullEvents()
	taken, ok := r.ApplyEarmark(5000, now)
	require.False(t, ok)
	require.Zero(t, taken)
	require.EqualValues(t, 10000, r.OnAccountPaise())
	require.Equal(t, receipt.EarmarkNone, r.Earmark())
	require.Empty(t, r.PullEvents())
}

// CheckNew is New's refusal, the number aside: every check New makes on the input, so a writer refuses a receipt before
// it takes the customer's money lock or a number. It builds nothing a caller sees.
func TestReceipt_CheckNewRefusesWhatNewRefuses(t *testing.T) {
	t.Parallel()
	ok := input()
	ok.NumberSeq = 0 // the number is taken after the check
	require.NoError(t, receipt.CheckNew(ok))
	for name, tc := range map[string]struct {
		mutate func(*receipt.NewInput)
		want   error
	}{
		"a cheque":               {func(in *receipt.NewInput) { in.Method = payment.MethodCheque }, receipt.ErrChequeUseRegister},
		"an order transfer":      {func(in *receipt.NewInput) { in.Method = payment.MethodOrderTransfer }, receipt.ErrTransferBySettlementOnly},
		"no amount":              {func(in *receipt.NewInput) { in.AmountPaise = 0 }, receipt.ErrInvalid},
		"a malformed customer":   {func(in *receipt.NewInput) { in.CustomerLeadID = "lead-7" }, receipt.ErrInvalid},
		"a reference too long":   {func(in *receipt.NewInput) { in.Reference = strings.Repeat("r", receipt.MaxReferenceChars+1) }, receipt.ErrInvalid},
		"notes too long":         {func(in *receipt.NewInput) { in.Notes = strings.Repeat("n", receipt.MaxNotesChars+1) }, receipt.ErrInvalid},
		"applied above it":       {func(in *receipt.NewInput) { in.AppliedPaise = in.AmountPaise + 1 }, receipt.ErrInvalid},
		"earmarked with applied": {func(in *receipt.NewInput) { in.OrderID, in.AppliedPaise = newID(), 1 }, receipt.ErrEarmarkTakesNoApplications},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := input()
			in.NumberSeq = 0
			tc.mutate(&in)
			require.ErrorIs(t, receipt.CheckNew(in), tc.want)
			in.NumberSeq = 7
			_, err := receipt.New(in)
			require.ErrorIs(t, err, tc.want, "New refuses it the same way")
		})
	}
}

// Credit is what the receipt holds to apply, without moving it: its money on account, or source_not_credit when it is
// cancelled, pending or held for an order. A receipt fully applied holds 0 (more than that is exceeds_credit, as
// UseCredit answers).
func TestReceipt_CreditDoesNotMove(t *testing.T) {
	t.Parallel()
	plain := mustNew(t, func(in *receipt.NewInput) { in.AppliedPaise = 6000 })
	got, err := plain.Credit()
	require.NoError(t, err)
	require.EqualValues(t, 4000, got)
	require.EqualValues(t, 4000, plain.OnAccountPaise(), "nothing moved")

	spent := mustNew(t, func(in *receipt.NewInput) { in.AppliedPaise = in.AmountPaise })
	got, err = spent.Credit()
	require.NoError(t, err)
	require.Zero(t, got)

	cancelled := mustNew(t, nil)
	require.NoError(t, cancelled.Cancel("entered twice", member(), actor, receipt.ForOrder{}, now))
	for name, r := range map[string]*receipt.Receipt{"cancelled": cancelled, "pending": token(t), "held": held(t)} {
		_, err := r.Credit()
		require.ErrorIs(t, err, creditapplication.ErrSourceNotCredit, name)
	}
}

// Final review contract Minor 7: an input refusal names its field (fieldcheck.Error), so the port answers errors[field].
func TestNew_RefusalsNameTheirField(t *testing.T) {
	t.Parallel()
	for field, mutate := range map[string]func(*receipt.NewInput){
		"method":       func(in *receipt.NewInput) { in.Method = "barter" },
		"amount_paise": func(in *receipt.NewInput) { in.AmountPaise = 0 },
	} {
		in := input()
		mutate(&in)
		_, err := receipt.New(in)
		require.ErrorIs(t, err, receipt.ErrInvalid, field)
		fe, ok := fieldcheck.Of(err)
		require.True(t, ok, "%s: %v", field, err)
		require.Equal(t, field, fe.Field)
	}
}

// What cancelling a receipt offers now is one rule the cancel command and the receipt read share: the receipt's own
// refusal, first met, and the choices for its order (the spec's table, F10).
func TestReceipt_OfferCancel(t *testing.T) {
	t.Parallel()
	by, at := member(), now

	plain := mustNew(t, nil)
	require.Equal(t, receipt.CancelOffer{}, plain.OfferCancel(nil, 0), "a receipt of no order cancels with no choice")

	pending := token(t)
	require.ErrorIs(t, pending.OfferCancel(nil, 0).Refusal, receipt.ErrEarmarkPending)

	refunded := mustNew(t, nil)
	require.NoError(t, refunded.Refund(1, now))
	require.ErrorIs(t, refunded.OfferCancel(nil, 0).Refusal, receipt.ErrRefunded)

	gone := mustNew(t, nil)
	require.NoError(t, gone.Cancel("x", by, actor, receipt.ForOrder{}, at))
	require.ErrorIs(t, gone.OfferCancel(nil, 0).Refusal, receipt.ErrAlreadyCancelled)

	transfer, err := receipt.NewTransfer(receipt.TransferInput{ID: receipt.ID(newID()), TenantID: tenancy.ID(newID()), NumberSeq: 12,
		CustomerLeadID: newID(), FromOrderID: newID(), OrderNumber: "SO-0042", AmountPaise: 5000, ReceivedOn: now, By: memberid.ID(newID()), Now: now})
	require.NoError(t, err)
	require.ErrorIs(t, transfer.OfferCancel(nil, 0).Refusal, receipt.ErrTransferNotReturned)
	require.NoError(t, transfer.OfferCancel(nil, 2000).Refusal)

	// a held token whose order is gone from the read (nil) offers no choice; the offer and the cancel's check agree
	require.Empty(t, held(t).OfferCancel(nil, 0).OrderChoices)
}

// AC3b A: a receipt has exactly one author, the member or the operator person; support's has no membership anywhere it is
// read, its event included (the session membership an operator's write moves with is never the author).
func TestReceipt_HasExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	person := newID()
	r := mustNew(t, func(in *receipt.NewInput) { in.By, in.OperatorPersonID = "", person })
	require.Equal(t, creditapplication.Author{OperatorPersonID: person}, r.CreatedBy())
	ev := r.PullEvents()[0].(receipt.Recorded)
	require.Equal(t, creditapplication.Author{OperatorPersonID: person}, ev.By)

	m := mustNew(t, nil)
	require.Empty(t, m.CreatedBy().OperatorPersonID)
	require.NotEmpty(t, m.CreatedBy().MembershipID)

	for name, mutate := range map[string]func(*receipt.NewInput){
		"both":    func(in *receipt.NewInput) { in.OperatorPersonID = person },
		"neither": func(in *receipt.NewInput) { in.By = "" },
	} {
		in := input()
		mutate(&in)
		_, err := receipt.New(in)
		require.ErrorIs(t, err, receipt.ErrInvalid, name)
	}
}

// AC3b B: "Try again" of a token that waits for its order's answer sends the receipt's request again: the same Recorded,
// by the person trying again (the actor the order's steps move with), the stall clock restarted. Only a pending receipt
// is waiting.
func TestReceipt_ResendToken(t *testing.T) {
	t.Parallel()
	r := token(t)
	first := r.PullEvents()[0].(receipt.Recorded)
	require.Equal(t, creditapplication.Author{MembershipID: first.Actor}, first.By, "a member's own membership is the actor")
	require.Equal(t, now, r.PendingSince())

	actor := memberid.ID(newID())
	later := now.Add(10 * time.Minute)
	require.NoError(t, r.ResendToken(actor, later))
	again := r.PullEvents()
	require.Len(t, again, 1)
	second := again[0].(receipt.Recorded)
	first.Actor = actor
	require.Equal(t, first, second, "the same request: the same receipt, its author unchanged, the actor the one trying again")
	require.Equal(t, later, r.PendingSince(), "the stall clock restarts")
	require.Equal(t, now, r.CreatedAt())

	require.True(t, r.HoldEarmark(later))
	require.ErrorIs(t, r.ResendToken(actor, later), receipt.ErrNotPending, "held: nothing is waiting")
	require.ErrorIs(t, mustNew(t, nil).ResendToken(actor, later), receipt.ErrNotPending, "no order: no token")
}

// AC3b fix wave I2: a held token whose order is invoiced waits for the invoice's money step; "Try again" of it restarts the stall
// clock (the later of the invoice and the last request), sends no event (the step is run by the command), and only a held
// receipt of an order has such a step.
func TestReceipt_RestartApplication(t *testing.T) {
	t.Parallel()
	r := token(t)
	invoicedAt := now.Add(time.Hour)
	require.ErrorIs(t, r.RestartApplication(invoicedAt), receipt.ErrNotPending, "pending: the order has not answered")
	require.True(t, r.HoldEarmark(now.Add(time.Minute)))
	r.PullEvents()

	later := invoicedAt.Add(10 * time.Minute)
	require.Equal(t, invoicedAt, receipt.HeldSince(invoicedAt, r.PendingSince()), "never retried: the invoice")
	require.NoError(t, r.RestartApplication(later))
	require.Equal(t, later, receipt.HeldSince(invoicedAt, r.PendingSince()), "the retry restarts the clock")
	events := r.PullEvents()
	require.Len(t, events, 1, "an intra-module fact: the retry")
	require.IsType(t, receipt.TokenApplicationRetried{}, events[0])
	require.ErrorIs(t, r.RestartApplication(time.Time{}), receipt.ErrInvalid)
	require.ErrorIs(t, mustNew(t, nil).RestartApplication(later), receipt.ErrNotPending, "no order: no token")
}

// AC3b part 3: "Try again" of a receipt cancel the order has not answered sends the cancel's own word to the order again: the
// same [receipt.Cancelled] (the choice, its money, the refund instruction, the actor), the stall clock restarted at the
// retry. Only a cancelled receipt of an order has such a step.
func TestReceipt_ResendCancel(t *testing.T) {
	t.Parallel()
	person := creditapplication.Author{OperatorPersonID: newID()}
	session := memberid.ID(newID())
	refund := &order.RefundInstruction{Method: "neft", Reference: "UTR-9", RefundedOn: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)}
	word := receipt.ForOrder{Choice: receipt.OrderCancel, Money: order.MoneyRefund, Refund: refund, MoneySeenPaise: 5000, OrderStateSeen: order.StateConfirmed}

	r := held(t)
	require.NoError(t, r.Cancel("token entered by mistake", person, session, word, now))
	evs := r.PullEvents()
	first := evs[len(evs)-1].(receipt.Cancelled)
	req, ok := r.CancelRequest()
	require.True(t, ok)
	require.Equal(t, receipt.CancelRequest{Actor: session, ForOrder: word, RequestedAt: now}, req)

	later := now.Add(20 * time.Minute)
	require.NoError(t, r.ResendCancel(later))
	again := r.PullEvents()
	require.Len(t, again, 1)
	require.Equal(t, first, again[0], "the same word to the order, from what the cancel kept")
	req, _ = r.CancelRequest()
	require.Equal(t, later, req.RequestedAt, "the stall clock restarts")
	require.Equal(t, now, *r.CancelledAt(), "the cancel's own moment stays")

	require.ErrorIs(t, token(t).ResendCancel(later), receipt.ErrNotPending, "not cancelled")
	plain := mustNew(t, nil)
	require.NoError(t, plain.Cancel("entered twice", person, session, receipt.ForOrder{}, now))
	require.ErrorIs(t, plain.ResendCancel(later), receipt.ErrNotPending, "a receipt of no order has no step")
}

// F10: what the person may choose for a cancelled token receipt's order.
func TestOrderChoicesFor(t *testing.T) {
	t.Parallel()
	ref := order.TokenRef{Kind: order.TokenReceipt, ID: "r-1"}
	with := func(state order.State, ref order.TokenRef) *order.Order {
		return order.UnmarshalFromDB(order.Snapshot{State: state, TokenRef: ref})
	}
	both := []receipt.OrderChoice{receipt.OrderBackToQuotation, receipt.OrderCancel}
	all := []receipt.OrderChoice{receipt.OrderKeep, receipt.OrderBackToQuotation, receipt.OrderCancel}
	for name, c := range map[string]struct {
		earmark   receipt.Earmark
		order     *order.Order
		want      []receipt.OrderChoice
		earmarked bool
	}{
		"held, token_paid":          {receipt.EarmarkHeld, with(order.StateTokenPaid, ref), both, true},
		"held, confirmed":           {receipt.EarmarkHeld, with(order.StateConfirmed, ref), all, true},
		"held, packed":              {receipt.EarmarkHeld, with(order.StatePacked, ref), all, true},
		"held, past packed":         {receipt.EarmarkHeld, with(order.StateInvoiced, ref), nil, true},
		"held, other money's token": {receipt.EarmarkHeld, with(order.StateTokenPaid, order.TokenRef{Kind: order.TokenReceipt, ID: "r-2"}), nil, true},
		"held, order not found":     {receipt.EarmarkHeld, nil, nil, true},
		"applied":                   {receipt.EarmarkApplied, with(order.StateConfirmed, ref), nil, true},
		"pending":                   {receipt.EarmarkPending, with(order.StateTokenPaid, ref), nil, false},
		"released":                  {receipt.EarmarkReleased, with(order.StateTokenPaid, ref), nil, false},
	} {
		choices, earmarked := receipt.OrderChoicesFor(receipt.UnmarshalFromDB(receipt.Snapshot{ID: "r-1", Earmark: c.earmark}), c.order)
		require.Equal(t, c.want, choices, name)
		require.Equal(t, c.earmarked, earmarked, name)
	}
}
