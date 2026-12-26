package order_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
)

func refundOn(day string) *order.RefundInstruction {
	on, err := time.Parse(time.DateOnly, day)
	if err != nil {
		panic(err)
	}
	return &order.RefundInstruction{Method: "neft", Reference: "UTR-1", RefundedOn: on}
}

// The person decides what an order's money does when it is cancelled (spec "Cancelling with money on it"): money on the
// order and no choice is required; a refund needs its instruction; an instruction without a refund is no choice; with
// nothing on the order no choice is needed, and one given is kept.
func TestCheckMoneyChoice(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		on      int64
		money   order.MoneyChoice
		refund  *order.RefundInstruction
		wantErr error
	}{
		{"money on it, no choice", 5000, "", nil, order.ErrMoneyChoiceRequired},
		{"money on it, kept as an advance", 5000, order.MoneyKeepAsAdvance, nil, nil},
		{"money on it, refunded with its instruction", 5000, order.MoneyRefund, refundOn("2026-05-26"), nil},
		{"money on it, refunded without an instruction", 5000, order.MoneyRefund, nil, order.ErrRefundRequired},
		{"an instruction with keep", 5000, order.MoneyKeepAsAdvance, refundOn("2026-05-26"), order.ErrInvalid},
		{"an instruction with no choice", 0, "", refundOn("2026-05-26"), order.ErrInvalid},
		{"a choice outside the set", 5000, "split", nil, order.ErrInvalid},
		{"nothing on it, no choice", 0, "", nil, nil},
		{"nothing on it, a choice given", 0, order.MoneyKeepAsAdvance, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := order.CheckMoneyChoice(c.on, c.money, c.refund)
			if c.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, c.wantErr)
		})
	}
}

// The money freed by a cancel (F2): an earmarked token's money always; before an invoice, the order's net payments;
// invoiced or dispatched (a cancellation note follows), what the bill took in, net of what was written off; delivered
// (no note), only an overpaid invoice's credit; an invoice whose receivable has not opened yet, as before the invoice.
func TestFreedMoney(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		f    order.MoneyFacts
		want int64
	}{
		{"a held token", order.MoneyFacts{State: order.StateTokenPaid, EarmarkedPaise: 30_000}, 30_000},
		{"a token and a cleared cheque before the invoice", order.MoneyFacts{State: order.StateConfirmed, EarmarkedPaise: 3_000, NetPaymentsPaise: 5_000}, 8_000},
		{"refunded beyond its payments", order.MoneyFacts{State: order.StateConfirmed, NetPaymentsPaise: -1}, 0},
		{"invoiced, token applied", order.MoneyFacts{State: order.StateInvoiced, Invoiced: true, ReceivableOpen: true, BilledPaise: 100_000,
			OutstandingPaise: 70_000}, 30_000},
		{"invoiced, part written off", order.MoneyFacts{State: order.StateInvoiced, Invoiced: true, ReceivableOpen: true, BilledPaise: 100_000,
			WrittenOffPaise: 10_000, OutstandingPaise: 60_000}, 30_000},
		{"dispatched, credited", order.MoneyFacts{State: order.StateDispatched, Invoiced: true, ReceivableOpen: true, BilledPaise: 100_000,
			CreditedPaise: 20_000, OutstandingPaise: 50_000}, 30_000},
		{"invoiced, nothing paid", order.MoneyFacts{State: order.StateInvoiced, Invoiced: true, ReceivableOpen: true, BilledPaise: 100_000,
			OutstandingPaise: 100_000}, 0},
		{"delivered and overpaid", order.MoneyFacts{State: order.StateDelivered, Invoiced: true, ReceivableOpen: true, BilledPaise: 100_000,
			OutstandingPaise: -2_000}, 2_000},
		{"delivered and owing", order.MoneyFacts{State: order.StateDelivered, Invoiced: true, ReceivableOpen: true, BilledPaise: 100_000,
			OutstandingPaise: 4_000}, 0},
		{"invoiced, its receivable still opening", order.MoneyFacts{State: order.StateInvoiced, Invoiced: true, EarmarkedPaise: 3_000,
			NetPaymentsPaise: 5_000}, 8_000},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, c.want, order.FreedMoney(c.f))
		})
	}
}

// A cancel stores the person's money choice ("" when no money was on the order) and carries it, with the refund
// instruction (never order state) and the operator person who cancelled inside the company's scope, in its event.
func TestOrder_CancelCarriesTheMoneyChoice(t *testing.T) {
	t.Parallel()
	actor := memberid.ID(ids.NewV7().String())
	person := ids.NewV7().String()
	at := fixedNow().Add(time.Hour)

	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	_ = o.PullEvents()
	refund := refundOn("2026-05-26")
	require.NoError(t, o.Cancel("customer withdrew", order.MoneyRefund, refund, actor, person, at))
	require.Equal(t, order.MoneyRefund, o.CancelMoney())
	events := o.PullEvents()
	require.Len(t, events, 1)
	ce, ok := events[0].(order.CancelledEvent)
	require.True(t, ok)
	require.Equal(t, order.MoneyRefund, ce.Money)
	require.Equal(t, refund, ce.Refund)
	require.Equal(t, actor, ce.CancelledByMembership)
	require.Equal(t, person, ce.CancelledByOperatorPersonID)

	plain, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.NoError(t, plain.Cancel("customer withdrew", "", nil, actor, "", at))
	require.Equal(t, order.MoneyChoice(""), plain.CancelMoney(), "no money on it: none stored")

	for _, c := range []struct {
		name   string
		money  order.MoneyChoice
		refund *order.RefundInstruction
		person string
	}{
		{"a choice outside the set", "split", nil, ""},
		{"a refund without its instruction", order.MoneyRefund, nil, ""},
		{"an instruction with keep", order.MoneyKeepAsAdvance, refundOn("2026-05-26"), ""},
		{"an instruction without a method", order.MoneyRefund, &order.RefundInstruction{RefundedOn: at}, ""},
		{"an instruction without a date", order.MoneyRefund, &order.RefundInstruction{Method: "neft"}, ""},
		{"an operator person who is no uuid", "", nil, "staff"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			x, err := order.New(sampleNewInput(t))
			require.NoError(t, err)
			require.ErrorIs(t, x.Cancel("customer withdrew", c.money, c.refund, actor, c.person, at), order.ErrInvalid)
			require.Equal(t, order.StateQuotationApproved, x.State(), "a refused cancel changes nothing")
		})
	}
}

// A token receipt cancelled while its order holds no choice for it (applied to the invoice, or the order moved on):
// the order no longer names the money, in any state but token_paid (where the token is the order's whole step); another
// ref, or none, is left alone.
func TestOrder_ClearToken(t *testing.T) {
	t.Parallel()
	actor := memberid.ID(ids.NewV7().String())
	at := fixedNow().Add(time.Hour)
	ref := order.TokenRef{Kind: order.TokenReceipt, ID: ids.NewV7().String()}

	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.NoError(t, o.RecordToken(ref, actor, at))
	require.False(t, o.ClearToken(ref), "token_paid keeps its token: the person's choice moves it")
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: at, ReservationRequestID: ids.NewV7().String()}))
	require.NoError(t, ordertest.Pack(o, actor, at))
	require.NoError(t, o.AttachInvoice(ids.NewV7().String(), actor, at))
	_ = o.PullEvents()
	require.False(t, o.ClearToken(order.TokenRef{Kind: order.TokenReceipt, ID: ids.NewV7().String()}), "another ref")
	require.True(t, o.ClearToken(ref))
	_, has := o.TokenRef()
	require.False(t, has)
	require.Equal(t, order.StateInvoiced, o.State())
	require.Empty(t, o.PullEvents(), "only the ref goes: the order does not move")
	require.False(t, o.ClearToken(ref), "a second clear finds no ref")
}

// A cancel's state refusal is known before the money is read (Task 10: the order's own refusal answers first, never a
// money question about an order that cannot be cancelled): a dispatching order is ErrDispatchInProgress; a
// dispatched, delivered or complete one ErrInvalidTransition (the goods left: they come back on a return); every
// state before that may be cancelled (a cancelled one again is the cancel's no-op).
func TestOrder_CheckCancel(t *testing.T) {
	t.Parallel()
	for _, state := range []order.State{order.StateQuotationApproved, order.StateTokenPaid, order.StateConfirmed, order.StatePacked,
		order.StateInvoiced} {
		require.NoError(t, advanceTo(t, state).CheckCancel(), state)
	}
	for _, state := range []order.State{order.StateDispatched, order.StateDelivered, order.StateComplete} {
		require.ErrorIs(t, advanceTo(t, state).CheckCancel(), order.ErrInvalidTransition, state)
	}
	dispatching := advanceTo(t, order.StateInvoiced)
	require.NoError(t, dispatching.StartDispatch(memberid.ID(ids.NewV7().String()), fixedNow()))
	require.ErrorIs(t, dispatching.CheckCancel(), order.ErrDispatchInProgress)
}

// Final money review Minor 2: one rule for the money on an order that may be paid back or kept once its receipts are
// released (the refund cap and the cancel's settlement both read it): invoiced, the invoice's credit not yet applied;
// never invoiced, the net payments; each at least 0, the other 0.
func TestRefundableOf(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		f           order.MoneyFacts
		credit, net int64
	}{
		"an overpaid invoice":        {order.MoneyFacts{Invoiced: true, ReceivableOpen: true, OutstandingPaise: -2_000, NetPaymentsPaise: 9_000}, 2_000, 0},
		"an invoice that still owes": {order.MoneyFacts{Invoiced: true, ReceivableOpen: true, OutstandingPaise: 500}, 0, 0},
		"never invoiced, paid":       {order.MoneyFacts{NetPaymentsPaise: 5_000, OutstandingPaise: -7}, 0, 5_000},
		"never invoiced, paid back":  {order.MoneyFacts{NetPaymentsPaise: -1}, 0, 0},
	} {
		credit, net := order.RefundableOf(tc.f)
		require.Equal(t, [2]int64{tc.credit, tc.net}, [2]int64{credit, net}, name)
	}
}

// What a cancel offers is one rule the cancel command and the order read share: money on the order offers keeping it as
// an advance or paying it back; nothing on it offers nothing; a cheque still in hand, or an invoice whose receivable has
// not opened, blocks the cancel's money whatever is on it, and every choice the offer lists passes CheckMoneyChoice.
func TestOfferCancelMoney(t *testing.T) {
	t.Parallel()
	both := []order.MoneyChoice{order.MoneyKeepAsAdvance, order.MoneyRefund}
	for _, c := range []struct {
		name    string
		facts   order.MoneyFacts
		cheques int
		freed   int64
		choices []order.MoneyChoice
		blocker order.CancelBlocker
	}{
		{"nothing on it", order.MoneyFacts{State: order.StateConfirmed}, 0, 0, nil, ""},
		{"earmarked token", order.MoneyFacts{State: order.StateConfirmed, EarmarkedPaise: 5_000}, 0, 5_000, both, ""},
		{"cheque in hand", order.MoneyFacts{State: order.StateConfirmed, EarmarkedPaise: 5_000}, 1, 5_000, nil, order.BlockedByCheques},
		{"receivable not open", order.MoneyFacts{State: order.StateInvoiced, Invoiced: true, EarmarkedPaise: 5_000}, 0, 5_000, nil, order.BlockedByOpening},
		{"cheque first", order.MoneyFacts{State: order.StateInvoiced, Invoiced: true}, 2, 0, nil, order.BlockedByCheques},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := order.OfferCancelMoney(c.facts, c.cheques)
			require.Equal(t, c.freed, got.FreedPaise)
			require.Equal(t, c.choices, got.Choices)
			require.Equal(t, c.blocker, got.Blocker)
			for _, m := range got.Choices {
				var refund *order.RefundInstruction
				if m == order.MoneyRefund {
					refund = refundOn("2026-12-16")
				}
				require.NoError(t, order.CheckMoneyChoice(got.FreedPaise, m, refund))
			}
		})
	}
}

// AC3b B: the cancel keeps its whole request on the order, in the same change as the cancel: the money choice, the refund
// instruction, where it was cancelled from and by whom (the author pair). The settlement and a retry read it from there.
func TestOrder_CancelKeepsItsRequest(t *testing.T) {
	t.Parallel()
	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	actor := memberid.ID(ids.NewV7().String())
	person := ids.NewV7().String()
	at := fixedNow().Add(time.Hour)
	refund := refundOn("2026-05-26")
	require.NoError(t, o.Cancel("customer changed mind", order.MoneyRefund, refund, actor, person, at))

	req, ok := o.CancelRequest()
	require.True(t, ok)
	require.Equal(t, order.CancelRequest{PriorState: order.StateQuotationApproved, Refund: refund, By: actor, OperatorPersonID: person, RequestedAt: at}, req)

	plain, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	_, ok = plain.CancelRequest()
	require.False(t, ok, "an order that is not cancelled has no request")
}

// A retry asks the settlement again: the same request, from the order, with the clock restarted; an order that is not
// cancelled has nothing to send.
func TestOrder_ResendCancellation(t *testing.T) {
	t.Parallel()
	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.ErrorIs(t, o.ResendCancellation(fixedNow()), order.ErrNotCancelled)
	o.PullEvents()

	actor := memberid.ID(ids.NewV7().String())
	at := fixedNow().Add(time.Hour)
	require.NoError(t, o.Cancel("customer changed mind", order.MoneyRefund, refundOn("2026-05-26"), actor, "", at))
	first := o.PullEvents()[0].(order.CancelledEvent)

	later := at.Add(10 * time.Minute)
	require.NoError(t, o.ResendCancellation(later))
	again := o.PullEvents()
	require.Len(t, again, 1)
	require.Equal(t, first, again[0], "the same request, as it was")
	req, _ := o.CancelRequest()
	require.Equal(t, later, req.RequestedAt, "the stall clock restarts")
	require.Equal(t, at, *o.CancelledAt(), "the cancel's own moment never moves")
}
