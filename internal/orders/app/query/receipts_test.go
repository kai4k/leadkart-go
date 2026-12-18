package query_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund/advancerefundtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication/creditapplicationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect/receipteffecttest"
)

// receiptsClock is the read's now: every stall below is judged against it.
var receiptsClock = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func receiptsNow() time.Time { return receiptsClock }

// rowsReader answers fixed rows and records the filter it was asked for.
type rowsReader struct {
	rows      []query.ReceiptRow
	resume    *query.ReceiptRow // where a read that stopped at its scan budget says it stopped
	asked     *query.ReceiptFilter
	askedSort listquery.Sort
}

func (r *rowsReader) ListReceiptsPage(_ context.Context, _ tenant.ID, f query.ReceiptFilter, sort listquery.Sort, _ pagination.Cursor, limit int) (query.ReceiptScan, error) {
	r.asked, r.askedSort = &f, sort
	return query.ReceiptScan{Rows: r.rows[:min(limit, len(r.rows))], Resume: r.resume}, nil
}

// The receipts list is the caller's lead scope: a scope with no leads reads nothing; a rep's passes its leads. Each row
// is stalled when its wait is past the saga's stall time: pending since it was recorded, held since its order was
// invoiced, cancelled with its order's step on the way since the cancel; never a fresh wait. A page holds what was
// asked and names the next.
func TestListReceiptsPage_ScopeStallAndPage(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(scopeTenant)
	old, fresh := receiptsClock.Add(-messaging.SagaStallAfter-time.Minute), receiptsClock.Add(-time.Minute)
	row := func(earmark string, created time.Time, mutate func(*query.ReceiptRow)) query.ReceiptRow {
		r := query.ReceiptRow{ReceiptRowView: query.ReceiptRowView{ID: uuid.NewString(), CustomerLeadID: "lead-mine", Earmark: earmark}, CreatedAt: created, PendingSince: created}
		if mutate != nil {
			mutate(&r)
		}
		return r
	}
	rows := []query.ReceiptRow{
		row("pending", old, nil),
		row("pending", fresh, nil),
		row("held", old, func(r *query.ReceiptRow) { r.OrderInvoicedAt = &old }),
		row("held", old, nil), // held before the invoice: no wait
		row("held", old, func(r *query.ReceiptRow) { r.OrderInvoicedAt, r.PendingSince = &old, fresh }), // asked again since: the clock restarted
		row("none", old, func(r *query.ReceiptRow) { r.CancelledAt, r.OrderEffectPending = &old, true }),
		row("none", old, func(r *query.ReceiptRow) { r.CancelledAt = &old }),
	}
	want := []bool{true, false, true, false, false, true, false}

	reader := &rowsReader{rows: rows}
	leads := &leadsFake{assignee: map[string]string{"lead-mine": scopeMe, "lead-other": scopePeer}}
	h := query.NewListReceiptsPageHandler(reader, leads, query.WithClock(receiptsNow))

	page, err := h.Handle(t.Context(), query.ListReceiptsPageQuery{TenantID: tid, Scope: leadscope.All(), PageSize: 5})
	require.NoError(t, err)
	require.False(t, reader.asked.RestrictToLeads, "the whole company is not narrowed")
	require.Len(t, page.Items, 5)
	require.True(t, page.HasMore)
	require.NotEmpty(t, page.NextCursor)
	for i, v := range page.Items {
		require.Equal(t, want[i], v.Stalled, "row %d", i)
	}

	mine := scopeOf(t, leadscope.Input{MembershipID: scopeMe})
	_, err = h.Handle(t.Context(), query.ListReceiptsPageQuery{TenantID: tid, Scope: mine, OrderID: "order-1"})
	require.NoError(t, err)
	require.True(t, reader.asked.RestrictToLeads)
	require.Equal(t, []string{"lead-mine"}, reader.asked.LeadIDs)
	require.Equal(t, "order-1", reader.asked.OrderID, "the order filter reaches the read")

	reader.asked = nil
	nobody := &leadsFake{assignee: map[string]string{}}
	page, err = query.NewListReceiptsPageHandler(reader, nobody).Handle(t.Context(), query.ListReceiptsPageQuery{TenantID: tid, Scope: mine})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.Nil(t, reader.asked, "a scope with no leads reads nothing")
}

// receiptBooks holds one company's orders, receipts, refunds and order effects in fakes.
type receiptBooks struct {
	tid      tenant.ID
	lead     string
	by       membership.ID
	orders   *ordertest.FakeRepository
	receipts *receipttest.FakeRepository
	refunds  *advancerefundtest.FakeRepository
	effects  *receipteffecttest.FakeRepository
	leads    *leadsFake
	apps     *creditapplicationtest.FakeRepository
	money    *fakeCancelMoney
	settling map[creditapplication.DocRef]bool
}

func newReceiptBooks() *receiptBooks {
	lead := uuid.NewString()
	return &receiptBooks{tid: tenant.ID(scopeTenant), lead: lead, by: membership.ID(uuid.NewString()), orders: ordertest.NewFakeRepository(),
		receipts: receipttest.NewFakeRepository(), refunds: advancerefundtest.NewFakeRepository(), effects: receipteffecttest.NewFakeRepository(),
		leads: &leadsFake{assignee: map[string]string{lead: scopeMe}}, apps: creditapplicationtest.NewFakeRepository(), money: &fakeCancelMoney{},
		settling: map[creditapplication.DocRef]bool{}}
}

func (b *receiptBooks) handler() query.GetReceiptHandler {
	return query.NewGetReceiptHandler(b.receipts, b.refunds, b.effects, b.orders, b.leads,
		query.NewReceiptCancelOfferHandler(b.apps, settlingBalances(b.settling), b.money), query.WithClock(receiptsNow))
}

// order stores an order of the books' customer, quotation_approved.
func (b *receiptBooks) order(t *testing.T) *order.Order {
	t.Helper()
	o, err := order.New(order.NewInput{NumberSeq: 42, ID: order.ID(uuid.NewString()), TenantID: b.tid, ApprovedQuotationID: quotation.ID(uuid.NewString()),
		CustomerLeadID: quotation.CustomerLeadID(b.lead), ConfirmedItems: []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1,
			UnitMrpPaise: 1_000, ListRatePaise: 1_000, UnitSalePaise: 1_000, HSN: "30049099"}},
		CreatedByMembershipID: b.by, Now: receiptsClock, TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, b.orders.Add(t.Context(), o))
	return o
}

// tokenFor stores a receipt held as o's token, the order token_paid by it, and returns the receipt.
func (b *receiptBooks) tokenFor(t *testing.T, o *order.Order) *receipt.Receipt {
	t.Helper()
	r, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: 7, CustomerLeadID: b.lead, AmountPaise: 5_000,
		Method: payment.MethodUPI, ReceivedOn: receiptsClock.Truncate(24 * time.Hour), OrderID: o.ID().String(), By: b.by, Now: receiptsClock})
	require.NoError(t, err)
	r.HoldEarmark(receiptsClock)
	require.NoError(t, b.receipts.Add(t.Context(), r))
	require.NoError(t, b.orders.UpdateByID(t.Context(), b.tid, o.ID(), func(x *order.Order) (bool, error) {
		return true, x.RecordToken(order.TokenRef{Kind: order.TokenReceipt, ID: r.ID().String()}, b.by, receiptsClock)
	}))
	return r
}

func (b *receiptBooks) cancel(t *testing.T, r *receipt.Receipt, at time.Time) {
	t.Helper()
	require.NoError(t, b.receipts.UpdateByID(t.Context(), b.tid, r.ID(), func(x *receipt.Receipt) (bool, error) {
		return true, x.Cancel("entered twice", creditapplication.Author{MembershipID: b.by}, b.by,
			receipt.ForOrder{Choice: receipt.OrderBackToQuotation, OrderStateSeen: order.StateTokenPaid}, at)
	}))
}

// A cancelled token receipt's order effect is pending while its order still names it and has not answered, then the
// recorded outcome (a failed one with its reason and the order's state); a receipt never cancelled has none. The
// pending effect stalls past the saga's stall time from the cancel.
func TestGetReceipt_OrderEffect(t *testing.T) {
	t.Parallel()
	b := newReceiptBooks()
	o := b.order(t)
	r := b.tokenFor(t, o)

	v, err := b.handler().Handle(t.Context(), query.GetReceiptQuery{TenantID: b.tid, ReceiptID: r.ID(), Scope: leadscope.All()})
	require.NoError(t, err)
	require.Nil(t, v.OrderEffect, "not cancelled: no order step")
	require.Equal(t, "held", v.Earmark)
	require.Equal(t, "RCT-0007", v.Number)

	b.cancel(t, r, receiptsClock.Add(-messaging.SagaStallAfter-time.Minute))
	v, err = b.handler().Handle(t.Context(), query.GetReceiptQuery{TenantID: b.tid, ReceiptID: r.ID(), Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, &query.OrderEffectView{Status: "pending"}, v.OrderEffect, "the order still names the receipt")
	require.True(t, v.Stalled, "the order's step waits past the stall time")
	require.Equal(t, "entered twice", v.CancelReason)
	require.Equal(t, b.by.String(), v.CancelledByMembershipID)

	e, err := receipteffect.New(receipteffect.NewInput{TenantID: b.tid, ReceiptID: receipteffect.ID(r.ID()), OrderID: o.ID().String(),
		Status: receipteffect.Failed, Reason: receipteffect.ReasonOrderMovedOn, OrderState: order.StateConfirmed, By: b.by, At: receiptsClock})
	require.NoError(t, err)
	require.NoError(t, b.effects.Add(t.Context(), e))
	v, err = b.handler().Handle(t.Context(), query.GetReceiptQuery{TenantID: b.tid, ReceiptID: r.ID(), Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, &query.OrderEffectView{Status: "failed", Reason: "order_moved_on", OrderState: "confirmed"}, v.OrderEffect)
	require.False(t, v.Stalled, "an answered step waits for nothing")
}

// A receipt's refunds are listed oldest first, the reversal unnumbered and naming the refund it undoes; the refund names
// its reversal. Outside the caller's lead scope the receipt is not found, and so is its scope probe.
func TestGetReceipt_RefundsAndScope(t *testing.T) {
	t.Parallel()
	b := newReceiptBooks()
	r, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: 3, CustomerLeadID: b.lead, AmountPaise: 9_000,
		Method: payment.MethodNEFT, ReceivedOn: receiptsClock.Truncate(24 * time.Hour), By: b.by, Now: receiptsClock})
	require.NoError(t, err)
	require.NoError(t, b.receipts.Add(t.Context(), r))
	refund, err := advancerefund.New(advancerefund.NewInput{ID: advancerefund.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: 1, CustomerLeadID: b.lead,
		ReceiptID: r.ID(), AmountPaise: 2_000, Method: payment.MethodUPI, PaidOn: receiptsClock.Truncate(24 * time.Hour),
		Author: creditapplication.Author{MembershipID: b.by}, Now: receiptsClock})
	require.NoError(t, err)
	require.NoError(t, b.refunds.Add(t.Context(), refund))
	reversal, err := advancerefund.NewReversal(refund, "paid twice", creditapplication.Author{MembershipID: b.by}, receiptsClock.Truncate(24*time.Hour),
		receiptsClock.Add(time.Minute), advancerefund.ID(uuid.NewString()))
	require.NoError(t, err)
	require.NoError(t, b.refunds.Add(t.Context(), reversal))

	v, err := b.handler().Handle(t.Context(), query.GetReceiptQuery{TenantID: b.tid, ReceiptID: r.ID(), Scope: leadscope.All()})
	require.NoError(t, err)
	require.Len(t, v.Refunds, 2)
	require.Equal(t, "RFD-0001", v.Refunds[0].Number)
	require.Equal(t, reversal.ID().String(), v.Refunds[0].ReversedByID)
	require.Empty(t, v.Refunds[1].Number, "a reversal has no number")
	require.Equal(t, refund.ID().String(), v.Refunds[1].ReversesID)
	require.Equal(t, "paid twice", v.Refunds[1].Reason)

	peer := scopeOf(t, leadscope.Input{MembershipID: scopePeer})
	_, err = b.handler().Handle(t.Context(), query.GetReceiptQuery{TenantID: b.tid, ReceiptID: r.ID(), Scope: peer})
	require.ErrorIs(t, err, query.ErrReceiptNotFound)
	require.ErrorIs(t, b.handler().InScope(t.Context(), query.GetReceiptQuery{TenantID: b.tid, ReceiptID: r.ID(), Scope: peer}), query.ErrReceiptNotFound)
	require.NoError(t, b.handler().InScope(t.Context(), query.GetReceiptQuery{TenantID: b.tid, ReceiptID: r.ID(), Scope: leadscope.All()}))

	// a reversal's scope probe: the refund's customer
	scope := query.NewCreditRecordScopeHandler(creditapplicationtest.NewFakeRepository(), b.refunds, b.leads)
	require.ErrorIs(t, scope.Handle(t.Context(), query.CreditRecordScopeQuery{TenantID: b.tid, AdvanceRefundID: refund.ID(), Scope: peer}),
		advancerefund.ErrNotFound)
	require.NoError(t, scope.Handle(t.Context(), query.CreditRecordScopeQuery{TenantID: b.tid, AdvanceRefundID: refund.ID(), Scope: leadscope.All()}))
	require.ErrorIs(t, scope.Handle(t.Context(), query.CreditRecordScopeQuery{TenantID: b.tid, ApplicationID: creditapplication.ID(uuid.NewString()),
		Scope: leadscope.All()}), creditapplication.ErrNotFound)
	require.Error(t, scope.Handle(t.Context(), query.CreditRecordScopeQuery{TenantID: b.tid, Scope: leadscope.All()}), "name one record")
}

// fixedEffects answers the order's failed effects, or nothing.
type fixedEffects struct {
	rows []query.ReceiptEffectView
	err  error
}

func (f fixedEffects) ListFailedByOrder(context.Context, tenant.ID, string) ([]query.ReceiptEffectView, error) {
	return f.rows, f.err
}

// The order read's receipt effects are never nil, and a read failure is the read's.
func TestOrderReceiptEffects_NeverNil(t *testing.T) {
	t.Parallel()
	got, err := query.NewOrderReceiptEffectsHandler(fixedEffects{}).Handle(t.Context(), query.OrderReceiptEffectsQuery{TenantID: "t", OrderID: "o"})
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Empty(t, got)
	_, err = query.NewOrderReceiptEffectsHandler(fixedEffects{err: errors.New("down")}).Handle(t.Context(), query.OrderReceiptEffectsQuery{TenantID: "t"})
	require.Error(t, err)
}

// Review M8: the customers' names are asked for the page's rows only, never for the extra row read to know a next page
// is there.
func TestListReceiptsPage_NamesThePageOnly(t *testing.T) {
	t.Parallel()
	rows := make([]query.ReceiptRow, 3)
	for i := range rows {
		rows[i] = query.ReceiptRow{ReceiptRowView: query.ReceiptRowView{ID: uuid.NewString(), CustomerLeadID: fmt.Sprintf("lead-%d", i), Earmark: "none"},
			PendingSince: receiptsClock.Add(-time.Duration(i) * time.Minute), CreatedAt: receiptsClock.Add(-time.Duration(i) * time.Minute)}
	}
	dir := &directoryFake{contacts: map[string]leadcontact.Contact{"lead-0": {Name: "Sharma Medicos"}, "lead-1": {Name: "Gupta Pharma"},
		"lead-2": {Name: "Next Page Chemists"}}}
	h := query.NewListReceiptsPageHandler(&rowsReader{rows: rows}, &leadsFake{}, query.WithClock(receiptsNow), query.WithCustomers(dir))
	page, err := h.Handle(t.Context(), query.ListReceiptsPageQuery{TenantID: tenant.ID(scopeTenant), Scope: leadscope.All(), PageSize: 2})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	require.Equal(t, []string{"Sharma Medicos", "Gupta Pharma"}, []string{page.Items[0].CustomerName, page.Items[1].CustomerName})
	require.Equal(t, 1, dir.contactsCalls)
	require.ElementsMatch(t, []string{"lead-0", "lead-1"}, dir.askedIDs, "the extra row is never named")
}

// settlingBalances answers, for each invoice asked, whether its order is being settled.
type settlingBalances map[creditapplication.DocRef]bool

func (s settlingBalances) Balances(_ context.Context, _ tenant.ID, _ int, refs []creditapplication.DocRef) (map[creditapplication.DocRef]creditapplication.Balance, error) {
	out := map[creditapplication.DocRef]creditapplication.Balance{}
	for _, ref := range refs {
		out[ref] = creditapplication.Balance{Ref: ref, OrderSettling: s[ref]}
	}
	return out, nil
}

// The receipt read says what cancelling the receipt offers now, from the rules the cancel runs: no choice for a receipt
// that keeps no order waiting, its own refusal once cancelled, the choices of a held token's order with the money
// cancel_order frees (cancel_order dropped while a cheque for the order is in hand), a transfer's refusal until a cheque
// of its order came back, and order_settling while an invoice its credit was applied to waits for its settlement.
func TestGetReceipt_CancelOffer(t *testing.T) {
	t.Parallel()
	b := newReceiptBooks()
	read := func(r *receipt.Receipt) query.ReceiptCancelView {
		t.Helper()
		v, err := b.handler().Handle(t.Context(), query.GetReceiptQuery{TenantID: b.tid, ReceiptID: r.ID(), Scope: leadscope.All()})
		require.NoError(t, err)
		return v.Cancel
	}

	o := b.order(t)
	token := b.tokenFor(t, o)
	b.money.facts = order.MoneyFacts{State: order.StateTokenPaid, EarmarkedPaise: 0}
	require.Equal(t, query.ReceiptCancelView{OrderChoices: []string{"back_to_quotation", "cancel_order"},
		Money: &query.HeldMoneyView{Receipts: []query.HeldReceiptView{}, Choices: []string{}}}, read(token), "nothing else on the order")

	b.money.facts = order.MoneyFacts{State: order.StateTokenPaid, NetPaymentsPaise: 2_000}
	require.Equal(t, &query.HeldMoneyView{AmountPaise: 2_000, Receipts: []query.HeldReceiptView{}, Choices: []string{"keep_as_advance", "refund"}},
		read(token).Money)

	b.money.cheques = []order.ChequeRef{{ID: uuid.NewString()}}
	got := read(token)
	require.Equal(t, []string{"back_to_quotation"}, got.OrderChoices, "the cancel would refuse cancel_order")
	require.Equal(t, "cheques_in_hand", got.Money.BlockedBy)

	b.cancel(t, token, receiptsClock)
	require.ErrorIs(t, read(token).Refusal, receipt.ErrAlreadyCancelled)
	require.Empty(t, read(token).OrderChoices)

	plain, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: 3, CustomerLeadID: b.lead, AmountPaise: 9_000,
		Method: payment.MethodNEFT, ReceivedOn: receiptsClock.Truncate(24 * time.Hour), By: b.by, Now: receiptsClock})
	require.NoError(t, err)
	require.NoError(t, b.receipts.Add(t.Context(), plain))
	require.Equal(t, query.ReceiptCancelView{OrderChoices: []string{}}, read(plain))

	transfer, err := receipt.NewTransfer(receipt.TransferInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: 4, CustomerLeadID: b.lead,
		FromOrderID: o.ID().String(), OrderNumber: "SO-0042", AmountPaise: 5_000, ReceivedOn: receiptsClock, By: b.by, Now: receiptsClock})
	require.NoError(t, err)
	require.NoError(t, b.receipts.Add(t.Context(), transfer))
	require.ErrorIs(t, read(transfer).Refusal, receipt.ErrTransferNotReturned)
	b.money.returned = 1_000
	require.NoError(t, read(transfer).Refusal)

	invoice := creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: uuid.NewString()}
	batch, err := creditapplication.NewBatch(creditapplication.NewInput{TenantID: b.tid, PartyID: b.lead, SourceKind: creditapplication.SourceReceipt,
		SourceID: plain.ID().String(), AppliedOn: receiptsClock.Truncate(24 * time.Hour), Author: creditapplication.Author{MembershipID: b.by}, Now: receiptsClock,
		Lines: []creditapplication.Line{{TargetKind: invoice.Kind, TargetID: invoice.ID, AmountPaise: 1_000}},
		NewID: func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }})
	require.NoError(t, err)
	require.NoError(t, b.apps.Add(t.Context(), batch))
	require.NoError(t, read(plain).Refusal)
	b.settling[invoice] = true
	require.ErrorIs(t, read(plain).Refusal, creditapplication.ErrOrderSettling)
}

// AC3b item 4: a receipt held for an order names the order's number (the order the money is held for); one for no order
// has none.
func TestGetReceipt_NamesItsOrder(t *testing.T) {
	t.Parallel()
	b := newReceiptBooks()
	o := b.order(t)
	token := b.tokenFor(t, o)
	v, err := b.handler().Handle(t.Context(), query.GetReceiptQuery{TenantID: b.tid, ReceiptID: token.ID(), Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, "SO-0042", v.OrderNumber)
}

// AC3b part 3: the single read stalls a receipt from the moment its request to the order was last sent, as the list does: a
// token just recorded is not stalled, one recorded long ago is, and a "Try again" (of the token, or of a cancel) restarts the
// wait.
func TestGetReceipt_AnswersTheStallFromTheLastRequest(t *testing.T) {
	t.Parallel()
	b := newReceiptBooks()
	old := receiptsClock.Add(-messaging.SagaStallAfter - time.Minute)
	read := func(r *receipt.Receipt) query.ReceiptView {
		v, err := b.handler().Handle(t.Context(), query.GetReceiptQuery{TenantID: b.tid, ReceiptID: r.ID(), Scope: leadscope.All()})
		require.NoError(t, err)
		return v
	}
	pending := func(at time.Time) *receipt.Receipt {
		o := b.order(t)
		r, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: 8, CustomerLeadID: b.lead, AmountPaise: 5_000,
			Method: payment.MethodUPI, ReceivedOn: receiptsClock.Truncate(24 * time.Hour), OrderID: o.ID().String(), By: b.by, Now: at})
		require.NoError(t, err)
		require.NoError(t, b.receipts.Add(t.Context(), r))
		return r
	}
	fresh, stale := pending(receiptsClock), pending(old)
	require.False(t, read(fresh).Stalled, "recorded just now")
	require.True(t, read(stale).Stalled, "recorded past the stall time")
	require.NoError(t, b.receipts.UpdateByID(t.Context(), b.tid, stale.ID(), func(x *receipt.Receipt) (bool, error) {
		return true, x.ResendToken(b.by, receiptsClock)
	}))
	require.False(t, read(stale).Stalled, "the retry restarted the wait")

	o := b.order(t)
	r := b.tokenFor(t, o)
	b.cancel(t, r, old)
	require.True(t, read(r).Stalled)
	require.NoError(t, b.receipts.UpdateByID(t.Context(), b.tid, r.ID(), func(x *receipt.Receipt) (bool, error) {
		return true, x.ResendCancel(receiptsClock)
	}))
	require.False(t, read(r).Stalled, "the retry of the cancel restarted the wait")
}

// AC3b part 3 (ADR 0089): the list reads in the sort asked, and its cursor stands on the last row's value of that sort (its
// date, or its amount), keyed by the sort. The filters reach the read as asked; a typed search is the prefix of the number and
// of the reference and the customers whose name starts with it, inside the caller's scope.
func TestListReceiptsPage_SortFiltersAndSearch(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(scopeTenant)
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	rows := []query.ReceiptRow{
		{ReceiptRowView: query.ReceiptRowView{ID: uuid.NewString(), CustomerLeadID: "lead-mine", AmountPaise: 700, ReceivedOn: day(9)}},
		{ReceiptRowView: query.ReceiptRowView{ID: uuid.NewString(), CustomerLeadID: "lead-mine", AmountPaise: 500, ReceivedOn: day(8)}},
		{ReceiptRowView: query.ReceiptRowView{ID: uuid.NewString(), CustomerLeadID: "lead-mine", AmountPaise: 300, ReceivedOn: day(7)}},
	}
	dir := &directoryFake{searchHits: []string{"lead-mine"}}
	reader := &rowsReader{rows: rows}
	h := query.NewListReceiptsPageHandler(reader, &leadsFake{}, query.WithClock(receiptsNow), query.WithCustomers(dir))
	date, amount := listquery.Sort{Key: "date", Dir: listquery.Desc}, listquery.Sort{Key: "amount", Dir: listquery.Asc}

	page, err := h.Handle(t.Context(), query.ListReceiptsPageQuery{TenantID: tid, Scope: leadscope.All(), Sort: date, PageSize: 2})
	require.NoError(t, err)
	byDate, err := pagination.DecodeBound(page.NextCursor, query.ReceiptsCursorBind(tid), "date:desc", pagination.ValueTime)
	require.NoError(t, err)
	require.Equal(t, rows[1].ID, byDate.ID)
	require.Equal(t, day(8), byDate.SortValue, "the last row's date")
	require.Equal(t, date, reader.askedSort)

	page, err = h.Handle(t.Context(), query.ListReceiptsPageQuery{TenantID: tid, Scope: leadscope.All(), Sort: amount, PageSize: 2})
	require.NoError(t, err)
	byAmount, err := pagination.DecodeBound(page.NextCursor, query.ReceiptsCursorBind(tid), "amount:asc", pagination.ValueNum)
	require.NoError(t, err)
	require.EqualValues(t, 500, *byAmount.Num, "the last row's amount")
	_, err = pagination.DecodeBound(page.NextCursor, query.ReceiptsCursorBind(tid), "date:desc", pagination.ValueTime)
	require.ErrorIs(t, err, pagination.ErrInvalidCursor, "a cursor is for the sort it was issued for")

	from, to := day(1), day(31)
	_, err = h.Handle(t.Context(), query.ListReceiptsPageQuery{TenantID: tid, Scope: leadscope.All(), Sort: date, Statuses: []string{"cancelled"},
		Methods: []string{"upi"}, ReceivedFrom: &from, ReceivedTo: &to, Search: "Rct-00"})
	require.NoError(t, err)
	f := reader.asked
	require.Equal(t, []string{"cancelled"}, f.Statuses)
	require.Equal(t, []string{"upi"}, f.Methods)
	require.Equal(t, &from, f.ReceivedFrom)
	require.Equal(t, &to, f.ReceivedTo)
	require.Equal(t, &query.ReceiptSearch{NumberPrefix: "RCT-00", ReferencePrefix: "rct-00", LeadIDs: []string{"lead-mine"}}, f.Search)
	require.Equal(t, 1, dir.searchCalls, "one directory search for the customers whose name starts with the text")

	_, err = h.Handle(t.Context(), query.ListReceiptsPageQuery{TenantID: tid, Scope: leadscope.All(), Sort: date})
	require.NoError(t, err)
	require.Nil(t, reader.asked.Search, "no text, no search")
}

// A receipts name search is read as a merge walk of its customers, so it answers at most query.MaxReceiptSearchCustomers of them
// (the most one walk takes): one more is search_too_broad, and the directory is asked for one more than the cap, never for the
// two thousand a plain list may bind.
func TestListReceiptsPage_NameSearchCountsAtMostTheWalkCap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		matches   int
		tooBroad  bool
		wantLimit int
	}{
		{"at the cap is answered", query.MaxReceiptSearchCustomers, false, query.MaxReceiptSearchCustomers + 1},
		{"one past the cap is refused", query.MaxReceiptSearchCustomers + 1, true, query.MaxReceiptSearchCustomers + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hits := make([]string, tc.matches)
			for i := range hits {
				hits[i] = fmt.Sprintf("lead-%d", i)
			}
			dir := &directoryFake{searchHits: hits}
			reader := &rowsReader{}
			_, err := query.NewListReceiptsPageHandler(reader, &leadsFake{}, query.WithClock(receiptsNow), query.WithCustomers(dir)).
				Handle(t.Context(), query.ListReceiptsPageQuery{TenantID: tenant.ID(scopeTenant), Scope: leadscope.All(), Search: "sha"})
			require.Equal(t, tc.wantLimit, dir.searchLimit)
			if tc.tooBroad {
				require.ErrorIs(t, err, query.ErrCustomerSearchTooBroad)
				return
			}
			require.NoError(t, err)
			require.Len(t, reader.asked.Search.LeadIDs, tc.matches)
		})
	}
}

// A read that spent its scan budget before the page filled is a short page, even an empty one, that says there is more and whose cursor
// stands on the last key the walk scanned.
func TestListReceiptsPage_AShortPageResumesAfterTheLastKeyScanned(t *testing.T) {
	t.Parallel()
	resume := query.ReceiptRow{ReceiptRowView: query.ReceiptRowView{ID: uuid.NewString(), AmountPaise: 4_200}}
	reader := &rowsReader{resume: &resume}
	h := query.NewListReceiptsPageHandler(reader, &leadsFake{assignee: map[string]string{}}, query.WithClock(receiptsNow))
	sort := listquery.Sort{Key: "amount", Dir: listquery.Desc}
	page, err := h.Handle(t.Context(), query.ListReceiptsPageQuery{TenantID: tenant.ID(scopeTenant), Scope: leadscope.All(), Sort: sort, PageSize: 5})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.True(t, page.HasMore)
	cur, err := pagination.DecodeBound(page.NextCursor, query.ReceiptsCursorBind(tenant.ID(scopeTenant)), sort.String(), pagination.ValueNum)
	require.NoError(t, err)
	require.Equal(t, resume.ID, cur.ID)
	require.NotNil(t, cur.Num)
	require.EqualValues(t, 4_200, *cur.Num)
}
