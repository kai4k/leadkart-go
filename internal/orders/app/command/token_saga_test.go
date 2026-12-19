package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication/creditapplicationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect/receipteffecttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/tokenanswer/tokenanswertest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// tokenLedger is the invoices' receivables as the token saga sees them, over the fakes: an invoice's receivable opens
// when it is refreshed, and owes the invoice less the money paid on it otherwise (Paid, a cleared cheque) and less the
// applications set against it. It is the saga's receivable refresher and balance reader.
// An invoice of an order that is cancelled reads OrderSettling (the fake has no settlements), as the adapter reads it.
type tokenLedger struct {
	lead      string
	orders    *ordertest.FakeRepository
	invoices  *invoicetest.FakeRepository
	apps      *creditapplicationtest.FakeRepository
	open      map[string]bool
	paid      map[string]int64
	refreshed int
}

func (l *tokenLedger) RefreshReceivable(ctx context.Context, tid tenant.ID, oid order.ID) error {
	inv, err := l.invoices.GetByOrderID(ctx, tid, oid)
	if errors.Is(err, invoice.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	l.open[inv.ID().String()] = true
	l.refreshed++
	return nil
}

func (l *tokenLedger) Balances(ctx context.Context, tid tenant.ID, offset int, refs []creditapplication.DocRef) (map[creditapplication.DocRef]creditapplication.Balance, error) {
	out := map[creditapplication.DocRef]creditapplication.Balance{}
	for _, ref := range refs {
		if ref.Kind != creditapplication.TargetInvoice {
			continue
		}
		inv, err := l.invoices.GetByID(ctx, tid, invoice.ID(ref.ID))
		if errors.Is(err, invoice.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		b := creditapplication.Balance{Ref: ref, PartyID: l.lead, DocumentDate: expiry.BusinessDay(inv.IssuedAt(), offset)}
		if o, err := l.orders.GetByID(ctx, tid, inv.OrderID()); err == nil {
			b.OrderSettling = o.State() == order.StateCancelled
		}
		if !l.open[ref.ID] {
			b.ReceivableOpening = true
		} else {
			b.OutstandingPaise = inv.GrandTotalPaise() - l.paid[ref.ID] - l.appliedTo(ref.ID)
		}
		out[ref] = b
	}
	return out, nil
}

func (l *tokenLedger) appliedTo(invoiceID string) int64 {
	var sum int64
	for _, a := range l.apps.Rows {
		switch {
		case a.TargetID() != invoiceID:
		case a.ReversesID() != "":
			sum -= a.AmountPaise() // a reversal gives its amount back
		default:
			sum += a.AmountPaise()
		}
	}
	return sum
}

// tokenRig is one customer's order of 100,000 paise (quotation_approved) and both sides of its token saga, over fakes.
type tokenRig struct {
	*creditBooks
	orders   *ordertest.FakeRepository
	invoices *invoicetest.FakeRepository
	events   *fakeEnqueuer
	answered *tokenanswertest.FakeRepository
	ledger   *tokenLedger
	orderID  order.ID
}

func newTokenRig(t *testing.T) *tokenRig {
	t.Helper()
	r := &tokenRig{creditBooks: newCreditBooks(), orders: ordertest.NewFakeRepository(), invoices: invoicetest.NewFakeRepository(), events: &fakeEnqueuer{},
		answered: tokenanswertest.NewFakeRepository()}
	r.ledger = &tokenLedger{lead: r.lead, orders: r.orders, invoices: r.invoices, apps: r.apps, open: map[string]bool{}, paid: map[string]int64{}}
	r.orderID = r.orderOf(t, r.lead)
	return r
}

// orderOf stores a quotation_approved order of lead of 100,000 paise (one line, no GST) and returns its id.
func (r *tokenRig) orderOf(t *testing.T, lead string) order.ID {
	t.Helper()
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: oID(), TenantID: r.tid, ApprovedQuotationID: qID(),
		CustomerLeadID: quotation.CustomerLeadID(lead), ConfirmedItems: []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1,
			UnitMrpPaise: 100_000, ListRatePaise: 100_000, UnitSalePaise: 100_000, HSN: "30049099"}},
		CreatedByMembershipID: r.by, Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.EqualValues(t, 100_000, o.GrandTotalPaise())
	require.NoError(t, r.orders.Add(t.Context(), o))
	return o.ID()
}

func (r *tokenRig) recordHandler() command.RecordReceiptHandler {
	return command.NewRecordReceiptHandler(fakeUoW{}, r.money, r.orders, r.receipts, r.apps, r.ledger, r.numbers, fakeTerms{days: 30, offset: 330}, now,
		func() receipt.ID { return receipt.ID(uuid.NewString()) }, func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) })
}

func (r *tokenRig) tokens() command.TokenMoney {
	return command.TokenMoney{Receipts: r.receipts, Applications: r.apps, Balances: r.ledger, Invoices: r.invoices,
		Terms: fakeTerms{days: 30, offset: 330}, Now: now, NewApplicationID: func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }}
}

// tokenCmd is a receipt of amount for the rig's order, received on 2026-05-31.
func (r *tokenRig) tokenCmd(amount int64) command.RecordReceiptCommand {
	return command.RecordReceiptCommand{TenantID: r.tid, By: r.by, Author: r.author, CustomerLeadID: r.lead, AmountPaise: amount,
		Method: string(payment.MethodUPI), ReceivedOn: day("2026-05-31"), OrderID: r.orderID.String()}
}

// record records a token receipt of amount for the rig's order and returns its id.
func (r *tokenRig) record(t *testing.T, amount int64) receipt.ID {
	t.Helper()
	res, err := r.recordHandler().Handle(t.Context(), r.tokenCmd(amount))
	require.NoError(t, err)
	return res.ReceiptID
}

// accept hands the receipt to the order, as the receipt_recorded subscriber does.
func (r *tokenRig) accept(t *testing.T, id receipt.ID) {
	t.Helper()
	require.NoError(t, command.NewAcceptTokenReceiptHandler(fakeUoW{}, r.orders, r.receipts, r.answered, r.events, now).Handle(t.Context(),
		command.AcceptTokenReceiptCommand{TenantID: r.tid, OrderID: r.orderID, ReceiptID: id, By: r.by}))
}

// hold is the money side of an accepted token, as the order_token_accepted subscriber runs it.
func (r *tokenRig) hold(t *testing.T, id receipt.ID) {
	t.Helper()
	require.NoError(t, command.NewHoldEarmarkHandler(fakeUoW{}, r.money, r.tokens()).Handle(t.Context(),
		command.HoldEarmarkCommand{TenantID: r.tid, OrderID: r.orderID, ReceiptID: id}))
}

// release is the money side of a refused token, as the order_token_refused subscriber runs it.
func (r *tokenRig) release(t *testing.T, id receipt.ID, reason receipt.ReleaseReason) {
	t.Helper()
	require.NoError(t, command.NewReleaseEarmarkHandler(fakeUoW{}, r.money, r.orders, r.receipts, now).Handle(t.Context(),
		command.ReleaseEarmarkCommand{TenantID: r.tid, OrderID: r.orderID, ReceiptID: id, Reason: reason}))
}

// issue confirms and packs the rig's order and issues its invoice by issuer; the receivable is not open yet.
func (r *tokenRig) issue(t *testing.T, issuer invoice.Issuer) invoice.ID {
	t.Helper()
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) {
		if err := o.Confirm(order.ConfirmInput{Actor: r.by, Now: now(), ReservationRequestID: uuid.NewString()}); err != nil {
			return false, err
		}
		return true, ordertest.Pack(o, r.by, now())
	}))
	res, err := command.NewInvoiceOrderHandler(fakeUoW{}, r.orders, r.invoices, invoicenumbertest.NewFakeAllocator(), invoiceDeps(stockFresh()), now,
		invID).Handle(t.Context(), command.InvoiceOrderCommand{TenantID: r.tid, OrderID: r.orderID, IssuedByMembership: r.by, Author: issuer})
	require.NoError(t, err)
	return res.InvoiceID
}

// openReceivable is the invoice's money step, as the invoice_issued subscriber runs it.
func (r *tokenRig) openReceivable(t *testing.T, inv invoice.ID) {
	t.Helper()
	require.NoError(t, command.NewOpenInvoiceReceivableHandler(fakeUoW{}, r.money, r.ledger, r.tokens()).Handle(t.Context(),
		command.OpenInvoiceReceivableCommand{TenantID: r.tid, InvoiceID: inv, OrderID: r.orderID, CustomerLeadID: r.lead}))
}

func (r *tokenRig) receipt(t *testing.T, id receipt.ID) *receipt.Receipt {
	t.Helper()
	got, err := r.receipts.GetByID(t.Context(), r.tid, id)
	require.NoError(t, err)
	return got
}

func (r *tokenRig) order(t *testing.T) *order.Order {
	t.Helper()
	o, err := r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.NoError(t, err)
	return o
}

func (r *tokenRig) outstanding(t *testing.T, inv invoice.ID) int64 {
	t.Helper()
	ref := creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: inv.String()}
	got, err := r.ledger.Balances(t.Context(), r.tid, 330, []creditapplication.DocRef{ref})
	require.NoError(t, err)
	require.False(t, got[ref].ReceivableOpening, "the receivable is open")
	return got[ref].OutstandingPaise
}

// answers is the order's answers the rig's order transactions enqueued, in order.
func (r *tokenRig) answers() (accepted []integrationevents.OrderTokenAcceptedV1, refused []integrationevents.OrderTokenRefusedV1) {
	for _, e := range r.events.events {
		switch a := e.(type) {
		case integrationevents.OrderTokenAcceptedV1:
			accepted = append(accepted, a)
		case integrationevents.OrderTokenRefusedV1:
			refused = append(refused, a)
		}
	}
	return accepted, refused
}

// onlyApplication is the one application written, and fails on any other count.
func (r *tokenRig) onlyApplication(t *testing.T) *creditapplication.Application {
	t.Helper()
	require.Len(t, r.apps.Rows, 1)
	for _, a := range r.apps.Rows {
		return a
	}
	return nil
}

// A receipt for an order is saved pending under the customer's money lock, whole and on account, and its one
// recorded event names the order; the order is not touched (the order answers by event).
func TestRecordReceipt_TokenIsPendingUntilTheOrderAnswers(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	drained := len(r.orders.DrainedEvents)
	id := r.record(t, 30_000)

	got := r.receipt(t, id)
	require.Equal(t, receipt.EarmarkPending, got.Earmark())
	require.Equal(t, r.orderID.String(), got.OrderID())
	require.EqualValues(t, 30_000, got.OnAccountPaise())
	require.Equal(t, []string{r.lead}, r.money.locked)
	require.Len(t, r.receipts.Events, 1)
	rec, ok := r.receipts.Events[0].(receipt.Recorded)
	require.True(t, ok)
	require.Equal(t, r.orderID.String(), rec.OrderID)
	require.Equal(t, order.StateQuotationApproved, r.order(t).State(), "the money write moves no order")
	require.Len(t, r.orders.DrainedEvents, drained)
	require.Empty(t, r.events.events, "and asks the order nothing in its transaction")
}

// The order's refusals an unlocked read decides come before any lock and any number: an order that is not there,
// another customer's order, and an order past its token. Nothing is written.
func TestRecordReceipt_TokenRefusalsBeforeAnyLock(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	other := r.orderOf(t, uuid.NewString())
	confirmed := r.orderOf(t, r.lead)
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, confirmed, func(o *order.Order) (bool, error) {
		if err := o.RecordToken(receiptToken(), r.by, now()); err != nil {
			return false, err
		}
		return true, o.Confirm(order.ConfirmInput{Actor: r.by, Now: now(), ReservationRequestID: uuid.NewString()})
	}))

	for _, tc := range []struct {
		name    string
		orderID string
		want    error
	}{
		{"an order that is not there", uuid.NewString(), order.ErrNotFound},
		{"another customer's order", other.String(), creditapplication.ErrNotSameParty},
		{"a confirmed order", confirmed.String(), order.ErrNotAwaitingToken},
	} {
		cmd := r.tokenCmd(30_000)
		cmd.OrderID = tc.orderID
		_, err := r.recordHandler().Handle(t.Context(), cmd)
		require.ErrorIs(t, err, tc.want, tc.name)
	}
	require.Empty(t, r.money.locked, "no money lock was taken")
	require.Empty(t, r.receipts.Receipts)
	r.requireNoNumberTaken(t)
}

// The order takes a pending receipt as its token (quotation_approved → token_paid, the receipt its ref) and answers
// accepted; the same receipt again answers accepted again and changes nothing, also once the order has moved on.
func TestAcceptTokenReceipt_AcceptsOnceAndAnswersAgain(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	id := r.record(t, 30_000)

	r.accept(t, id)
	o := r.order(t)
	require.Equal(t, order.StateTokenPaid, o.State())
	ref, has := o.TokenRef()
	require.True(t, has)
	require.Equal(t, order.TokenRef{Kind: order.TokenReceipt, ID: id.String()}, ref)
	accepted, refused := r.answers()
	require.Len(t, accepted, 1)
	require.Empty(t, refused)
	require.Equal(t, integrationevents.OrderTokenAcceptedV1{TenantIDClaim: uuid.MustParse(r.tid.String()), OrderID: r.orderID.String(),
		ReceiptID: id.String(), AcceptedAtUTC: now()}, accepted[0])
	drained := len(r.orders.DrainedEvents)

	r.accept(t, id)
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) {
		return true, o.Confirm(order.ConfirmInput{Actor: r.by, Now: now(), ReservationRequestID: uuid.NewString()})
	}))
	drained++
	r.accept(t, id)
	accepted, refused = r.answers()
	require.Len(t, accepted, 3, "a redelivery answers accepted again")
	require.Empty(t, refused)
	require.Len(t, r.orders.DrainedEvents, drained, "and changes nothing")
	require.Equal(t, order.StateConfirmed, r.order(t).State())
}

// The order refuses a token it cannot take, with the reason, and stays as it is: a cancelled order (order_cancelled),
// an order whose token a cleared cheque paid (token_already_recorded), and an order past its token
// (order_not_awaiting_token).
func TestAcceptTokenReceipt_RefusesWithTheReason(t *testing.T) {
	t.Parallel()
	cheque := order.TokenRef{Kind: order.TokenChequePayment, ID: uuid.NewString()}
	for _, tc := range []struct {
		name   string
		before func(*order.Order, membership.ID) error
		want   receipt.ReleaseReason
		state  order.State
	}{
		{"cancelled", func(o *order.Order, by membership.ID) error {
			return o.Cancel("customer changed mind", "", nil, by, "", now())
		},
			receipt.ReleaseOrderCancelled, order.StateCancelled},
		{"token paid by a cheque", func(o *order.Order, by membership.ID) error { return o.RecordToken(cheque, by, now()) },
			receipt.ReleaseTokenAlreadyRecorded, order.StateTokenPaid},
		{"confirmed on a cheque token", func(o *order.Order, by membership.ID) error {
			if err := o.RecordToken(cheque, by, now()); err != nil {
				return err
			}
			return o.Confirm(order.ConfirmInput{Actor: by, Now: now(), ReservationRequestID: uuid.NewString()})
		}, receipt.ReleaseOrderNotAwaitingToken, order.StateConfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTokenRig(t)
			id := r.record(t, 30_000)
			require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) { return true, tc.before(o, r.by) }))
			drained := len(r.orders.DrainedEvents)

			r.accept(t, id)
			accepted, refused := r.answers()
			require.Empty(t, accepted)
			require.Equal(t, []integrationevents.OrderTokenRefusedV1{{TenantIDClaim: uuid.MustParse(r.tid.String()), OrderID: r.orderID.String(),
				ReceiptID: id.String(), Reason: string(tc.want), RefusedAtUTC: now()}}, refused)
			require.Equal(t, tc.state, r.order(t).State())
			require.Len(t, r.orders.DrainedEvents, drained, "a refusal changes no order")

			r.release(t, id, tc.want)
			got := r.receipt(t, id)
			if tc.want == receipt.ReleaseOrderCancelled {
				// final money review I2: the cancel's settlement owns the money of a cancelled order; the refusal leaves it
				require.Equal(t, receipt.EarmarkPending, got.Earmark(), "the settlement releases it, as the person chose")
				return
			}
			require.Equal(t, receipt.EarmarkReleased, got.Earmark())
			require.Equal(t, tc.want, got.EarmarkReason())
		})
	}
}

// Task 7 review C1: the order remembers its answer to each receipt. A receipt refused because a cleared cheque paid the
// token, redelivered after that cheque bounced and the order went back to waiting for its token, is refused again with
// the same reason: the order never takes it (its release is on its way to the money side).
func TestAcceptTokenReceipt_ARedeliveryAnswersWhatTheOrderAnsweredFirst(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	cheque := order.TokenRef{Kind: order.TokenChequePayment, ID: uuid.NewString()}
	id := r.record(t, 30_000)
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) { return true, o.RecordToken(cheque, r.by, now()) }))
	r.accept(t, id)
	_, refused := r.answers()
	require.Len(t, refused, 1)
	require.Equal(t, string(receipt.ReleaseTokenAlreadyRecorded), refused[0].Reason)

	// the cheque bounces after clearance: the order gives its token back and waits for one again
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) { return o.ReopenToken(cheque, r.by, now()) }))
	require.Equal(t, order.StateQuotationApproved, r.order(t).State())

	r.accept(t, id) // receipt_recorded redelivered before the release was handled (the receipt is still pending)
	accepted, refused := r.answers()
	require.Empty(t, accepted, "a refused receipt is never accepted later")
	require.Len(t, refused, 2)
	require.Equal(t, refused[0], refused[1], "the same answer, the same reason")
	o := r.order(t)
	require.Equal(t, order.StateQuotationApproved, o.State(), "no token_paid")
	_, has := o.TokenRef()
	require.False(t, has)
}

// Every hop of the saga delivered twice acts once: the order takes the token once, the money side holds it once, and
// the invoice's money step applies it once.
func TestTokenSaga_EachEventHandledTwiceActsOnce(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	id := r.record(t, 30_000)
	r.accept(t, id)
	r.accept(t, id)
	r.hold(t, id)
	r.hold(t, id)
	held := 0
	for _, e := range r.receipts.Events {
		if _, ok := e.(receipt.TokenHeld); ok {
			held++
		}
	}
	require.Equal(t, 1, held, "one hold")
	inv := r.issue(t, invoice.Issuer{MembershipID: r.by})
	r.openReceivable(t, inv)
	r.openReceivable(t, inv)
	r.hold(t, id) // a late redelivery of the acceptance

	require.Equal(t, 1, r.apps.Batches, "one application")
	require.EqualValues(t, 30_000, r.onlyApplication(t).AmountPaise())
	require.Equal(t, receipt.EarmarkApplied, r.receipt(t, id).Earmark())
	require.EqualValues(t, 70_000, r.outstanding(t, inv))
}

// The acceptance can reach the money side after the order was confirmed, packed and invoiced and its receivable
// opened (the order moved on while the hold was in flight): the hold still applies the token to the invoice.
func TestTokenSaga_AcceptedAfterTheInvoiceStillApplies(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	id := r.record(t, 30_000)
	r.accept(t, id)
	inv := r.issue(t, invoice.Issuer{MembershipID: r.by})
	r.openReceivable(t, inv)
	require.Equal(t, receipt.EarmarkPending, r.receipt(t, id).Earmark(), "the money step found nothing held")
	require.Zero(t, r.apps.Batches)

	r.hold(t, id)
	require.Equal(t, receipt.EarmarkApplied, r.receipt(t, id).Earmark())
	require.EqualValues(t, 30_000, r.onlyApplication(t).AmountPaise())
	require.EqualValues(t, 70_000, r.outstanding(t, inv))
}

// A refusal handled again after the receipt was released, or reaching a receipt the order holds, changes nothing.
func TestTokenSaga_RefusedAfterReleaseIsANoOp(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	id := r.record(t, 30_000)
	r.release(t, id, receipt.ReleaseTokenAlreadyRecorded)
	events := len(r.receipts.Events)
	r.release(t, id, receipt.ReleaseTokenAlreadyRecorded)
	r.release(t, id, receipt.ReleaseOrderNotAwaitingToken)
	require.Len(t, r.receipts.Events, events, "a released receipt is not released again")
	got := r.receipt(t, id)
	require.Equal(t, receipt.EarmarkReleased, got.Earmark())
	require.Equal(t, receipt.ReleaseTokenAlreadyRecorded, got.EarmarkReason())
	r.accept(t, id) // the receipt reaching its order late, after its money went back to the customer
	accepted, refused := r.answers()
	require.Empty(t, accepted, "an order never takes a released receipt")
	require.Empty(t, refused)
	require.Equal(t, order.StateQuotationApproved, r.order(t).State())

	held := r.record(t, 20_000)
	r.accept(t, held) // the order takes this one: the first never reached it
	r.hold(t, held)
	r.release(t, held, receipt.ReleaseOrderNotAwaitingToken)
	require.Equal(t, receipt.EarmarkHeld, r.receipt(t, held).Earmark(), "a refusal never releases a held receipt")
}

// The token's application is authored by whoever issued the invoice, on the late path too: an operator person issued
// it, the acceptance is handled afterwards, and the application names the operator person with no membership.
func TestTokenSaga_AcceptedAfterTheInvoiceIsAuthoredByTheIssuer(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	id := r.record(t, 30_000)
	r.accept(t, id)
	operator := uuid.NewString()
	inv := r.issue(t, invoice.Issuer{OperatorPersonID: operator})
	r.openReceivable(t, inv)
	r.hold(t, id)

	a := r.onlyApplication(t)
	require.Equal(t, creditapplication.Author{OperatorPersonID: operator}, a.Author())
	require.Empty(t, a.Author().MembershipID)
	require.Equal(t, day("2026-06-01"), a.AppliedOn(), "applied on the invoice's business day")
}

// A held token of 30,000 on an invoice of 100,000: the money step opens the receivable and applies the token to it, by
// the invoice's issuer: 70,000 is outstanding and the receipt is applied, nothing left on account.
func TestInvoiceReceivable_AppliesTheHeldToken(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	id := r.record(t, 30_000)
	r.accept(t, id)
	r.hold(t, id)
	require.Equal(t, receipt.EarmarkHeld, r.receipt(t, id).Earmark())
	require.Zero(t, r.apps.Batches, "no invoice yet: nothing to apply")

	inv := r.issue(t, invoice.Issuer{MembershipID: r.by})
	r.openReceivable(t, inv)
	a := r.onlyApplication(t)
	require.EqualValues(t, 30_000, a.AmountPaise())
	require.Equal(t, creditapplication.SourceReceipt, a.SourceKind())
	require.Equal(t, id.String(), a.SourceID())
	require.Equal(t, inv.String(), a.TargetID())
	require.Equal(t, creditapplication.Author{MembershipID: r.by}, a.Author())
	require.EqualValues(t, 70_000, r.outstanding(t, inv))
	got := r.receipt(t, id)
	require.Equal(t, receipt.EarmarkApplied, got.Earmark())
	require.Zero(t, got.OnAccountPaise())
	require.Equal(t, 1, r.ledger.refreshed)
}

// F12: the token is applied up to what the invoice still owes. A cheque of 80,000 cleared on the order of 100,000, a
// held token of 30,000: 20,000 is applied, 10,000 stays on account, and the receipt is applied.
func TestInvoiceReceivable_CapsAtWhatTheInvoiceStillOwes(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	id := r.record(t, 30_000)
	r.accept(t, id)
	r.hold(t, id)
	inv := r.issue(t, invoice.Issuer{MembershipID: r.by})
	r.ledger.paid[inv.String()] = 80_000

	r.openReceivable(t, inv)
	require.EqualValues(t, 20_000, r.onlyApplication(t).AmountPaise())
	got := r.receipt(t, id)
	require.Equal(t, receipt.EarmarkApplied, got.Earmark())
	require.EqualValues(t, 10_000, got.OnAccountPaise())
	require.Zero(t, r.outstanding(t, inv))
}

// F22: the credit a confirm asks for is the order less what it was paid and less the token it holds. An order of
// 100,000 holding a token receipt of 30,000 asks for 70,000: a limit of 70,000 confirms it, one paisa less holds it.
func TestConfirmOrder_UnpaidCountsTheHeldReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		limit int64
		want  order.State
	}{{70_000, order.StateConfirmed}, {69_999, order.StateTokenPaid}} {
		r := newTokenRig(t)
		id := r.record(t, 30_000)
		r.accept(t, id)
		r.hold(t, id)
		_, err := command.NewConfirmOrderHandler(fakeUoW{}, r.orders, quotationtest.NewFakeRepository(), paymenttest.NewFakeRepository(), r.receipts, liveTokens{},
			&fakeEnqueuer{}, customeraccounttest.NewFakeRepository(), customeraccounttest.NewFakeExposure(), creditOn(tc.limit, "block"), now, uuid.NewString).
			Handle(t.Context(), command.ConfirmOrderCommand{TenantID: r.tid, OrderID: r.orderID, ConfirmedByMembership: r.by})
		if tc.want == order.StateTokenPaid {
			var hold *command.CreditHoldError
			require.ErrorAs(t, err, &hold, "limit %d", tc.limit)
		} else {
			require.NoError(t, err, "limit %d", tc.limit)
		}
		require.Equal(t, tc.want, r.order(t).State(), "limit %d", tc.limit)
	}
}

// Final money review I2: the settlement of an order's cancel is the single owner of its token money. The order's
// refusal for a cancel (order_cancelled) releases nothing: the receipt stays pending, with all its money, for the
// settlement to release and refund or keep as the person chose, whatever order the two arrive in. Handled again, it
// still changes nothing.
func TestReleaseEarmark_AnOrderCancelledRefusalLeavesTheMoneyToTheSettlement(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	id := r.record(t, 30_000)
	events := len(r.receipts.Events)
	r.release(t, id, receipt.ReleaseOrderCancelled)
	r.release(t, id, receipt.ReleaseOrderCancelled)
	got := r.receipt(t, id)
	require.Equal(t, receipt.EarmarkPending, got.Earmark())
	require.EqualValues(t, 30_000, got.OnAccountPaise())
	require.Len(t, r.receipts.Events, events, "nothing moved")
}

// Final money review I1: the order's acceptance held after the order was cancelled (its invoice issued and open) applies
// nothing to the invoice: a cancelled order's invoice is no target, and the cancel's settlement releases the held
// receipt and refunds or keeps it as the person chose.
func TestTokenSaga_HeldAfterTheCancelAppliesNothingToTheInvoice(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	id := r.record(t, 30_000)
	r.accept(t, id)
	inv := r.issue(t, invoice.Issuer{MembershipID: r.by})
	r.openReceivable(t, inv)
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) {
		return true, o.Cancel("customer withdrew", order.MoneyRefund, &order.RefundInstruction{Method: "neft", RefundedOn: now()}, r.by, "", now())
	}))

	r.hold(t, id)
	require.Equal(t, receipt.EarmarkHeld, r.receipt(t, id).Earmark(), "held, for the settlement to release")
	require.Zero(t, r.apps.Batches, "nothing applied to the cancelled order's invoice")
	require.EqualValues(t, 100_000, r.outstanding(t, inv))
}

// AC3b B: "Try again" of a token the order has not answered sends the receipt's request again, as the person trying again
// (the actor the order moves with), under the customer's money lock. A receipt the order already answered (held, released)
// or one that is no token has nothing pending.
func TestResendTokenReceipt(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	resend := r.resendHandler()
	id := r.record(t, 30_000)
	r.receipts.Events = nil

	actor := membership.ID(uuid.NewString())
	require.NoError(t, resend.Handle(t.Context(), command.ResendTokenReceiptCommand{TenantID: r.tid, ReceiptID: id, By: actor}))
	require.Len(t, r.receipts.Events, 1)
	sent := r.receipts.Events[0].(receipt.Recorded)
	require.Equal(t, id, sent.ReceiptID)
	require.Equal(t, r.orderID.String(), sent.OrderID)
	require.Equal(t, actor, sent.Actor)

	r.accept(t, id)
	r.hold(t, id)
	require.ErrorIs(t, resend.Handle(t.Context(), command.ResendTokenReceiptCommand{TenantID: r.tid, ReceiptID: id, By: actor}), command.ErrNothingPending,
		"held: the order answered")

	plain, err := r.recordHandler().Handle(t.Context(), command.RecordReceiptCommand{TenantID: r.tid, By: r.by, Author: r.author, CustomerLeadID: r.lead,
		AmountPaise: 100, Method: string(payment.MethodUPI), ReceivedOn: day("2026-05-31")})
	require.NoError(t, err)
	require.ErrorIs(t, resend.Handle(t.Context(), command.ResendTokenReceiptCommand{TenantID: r.tid, ReceiptID: plain.ReceiptID, By: actor}), command.ErrNothingPending)
	require.ErrorIs(t, resend.Handle(t.Context(), command.ResendTokenReceiptCommand{TenantID: r.tid, ReceiptID: receipt.ID(uuid.NewString()), By: actor}), receipt.ErrNotFound)
}

// AC3b B: dismissing a failed notice records who, when and why and leaves the outcome as it was; a receipt with no failed
// step, or one already dismissed, has nothing to dismiss.
func TestDismissReceiptEffect(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	dismiss := command.NewDismissReceiptEffectHandler(fakeUoW{}, r.effects, receipteffecttest.NewFakeDismissals(r.effects), now)
	failed, err := receipteffect.New(receipteffect.NewInput{TenantID: r.tid, ReceiptID: receipteffect.ID(uuid.NewString()), OrderID: uuid.NewString(),
		Status: receipteffect.Failed, Reason: receipteffect.ReasonOrderMovedOn, OrderState: order.StateInvoiced, By: r.by, At: now()})
	require.NoError(t, err)
	require.NoError(t, r.effects.Add(t.Context(), failed))
	cmd := command.DismissReceiptEffectCommand{TenantID: r.tid, ReceiptID: receipt.ID(failed.ReceiptID()), Author: creditapplication.Author{MembershipID: r.by},
		Reason: "The order was invoiced by hand."}

	require.NoError(t, dismiss.Handle(t.Context(), cmd))
	got, err := r.effects.GetByID(t.Context(), r.tid, failed.ReceiptID())
	require.NoError(t, err)
	require.Equal(t, receipteffect.Failed, got.Status(), "the failed row stays")
	require.NotNil(t, got.Dismissal())
	require.Equal(t, cmd.Author, got.Dismissal().By())
	require.Equal(t, cmd.Reason, got.Dismissal().Reason())
	require.Equal(t, now().UTC().Truncate(time.Microsecond), got.Dismissal().At())

	require.ErrorIs(t, dismiss.Handle(t.Context(), cmd), command.ErrNothingPending, "dismissed already")
	cmd.ReceiptID = receipt.ID(uuid.NewString())
	require.ErrorIs(t, dismiss.Handle(t.Context(), cmd), command.ErrNothingPending, "no step recorded")
	other, err := receipteffect.New(receipteffect.NewInput{TenantID: r.tid, ReceiptID: receipteffect.ID(uuid.NewString()), OrderID: uuid.NewString(),
		Status: receipteffect.Failed, Reason: receipteffect.ReasonMoneyChanged, OrderState: order.StateInvoiced, By: r.by, At: now()})
	require.NoError(t, err)
	require.NoError(t, r.effects.Add(t.Context(), other))
	cmd.ReceiptID, cmd.Reason = receipt.ID(other.ReceiptID()), "short"
	require.ErrorIs(t, dismiss.Handle(t.Context(), cmd), receipteffect.ErrInvalid)
}

func (r *tokenRig) resendHandler() command.ResendTokenReceiptHandler {
	return command.NewResendTokenReceiptHandler(fakeUoW{}, r.money, r.receipts, command.NewOpenInvoiceReceivableHandler(fakeUoW{}, r.money, r.ledger, r.tokens()), now)
}

// AC3b fix wave I2: a token held by an order that is invoiced waits for the invoice's money step (the receivable, then the
// application). "Try again" of it runs that step again, under the customer's money lock, so the receivable opens and the
// held amount is applied once; a held token whose order is not invoiced has nothing waiting, and once applied nothing is
// pending either.
func TestResendTokenReceipt_HeldAtTheInvoiceRunsTheInvoiceStep(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	resend := r.resendHandler()
	cmd := func(id receipt.ID) command.ResendTokenReceiptCommand {
		return command.ResendTokenReceiptCommand{TenantID: r.tid, ReceiptID: id, By: membership.ID(uuid.NewString())}
	}
	id := r.record(t, 30_000)
	r.accept(t, id)
	r.hold(t, id)
	require.ErrorIs(t, resend.Handle(t.Context(), cmd(id)), command.ErrNothingPending, "held, the order not invoiced: the invoice has not asked for it")

	inv := r.issue(t, invoice.Issuer{MembershipID: r.by}) // its money step (the event) never ran
	require.Equal(t, receipt.EarmarkHeld, r.receipt(t, id).Earmark())
	require.NoError(t, resend.Handle(t.Context(), cmd(id)))
	require.Equal(t, receipt.EarmarkApplied, r.receipt(t, id).Earmark(), "the invoice's step ran again")
	require.EqualValues(t, 70_000, r.outstanding(t, inv), "the receivable opened and the token was applied to it")
	require.Equal(t, int64(30_000), r.onlyApplication(t).AmountPaise())

	require.ErrorIs(t, resend.Handle(t.Context(), cmd(id)), command.ErrNothingPending, "applied: nothing waits")
	require.Len(t, r.apps.Rows, 1, "applied once")
}
