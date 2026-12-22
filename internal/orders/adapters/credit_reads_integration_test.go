//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.
// arch-test:sql-contract — the credit reads (apply credit plan 2 Task 14) on real Postgres under RLS: a customer's
// credits to apply, and the credit-application lists with their documents' numbers, over books written by the real
// commands under the customer's money lock.

package adapters_test

import (
	"cmp"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// everyLead is the lead source of a whole-company caller over leads that are all there.
type everyLead struct{}

func (everyLead) LeadIDsAssignedTo(context.Context, tenancy.ID, []string) ([]string, error) {
	return nil, nil
}

func (everyLead) AssigneeOf(context.Context, tenancy.ID, string) (string, bool, error) {
	return "", true, nil
}

// customerCredits reads the customer's credits as GET /orders/customers/{customerLeadId}/credits does, for the whole
// company.
func (b moneyBooks) customerCredits(lead string) query.CustomerCredits {
	b.t.Helper()
	got, err := query.NewGetCustomerCreditsHandler(adapters.NewCreditReader(b.pool, b.tx), everyLead{},
		query.WithPolicy(adapters.NewPolicyReplicaRepository(b.pool, b.tx))).
		Handle(b.ctx, query.GetCustomerCreditsQuery{TenantID: b.tid, CustomerLeadID: lead, Scope: leadscope.All()})
	require.NoError(b.t, err)
	return got
}

// recordOnAccount records a receipt of amount with no bill, received on day, and answers it.
func (b moneyBooks) recordOnAccount(lead string, amount int64, day time.Time) *receipt.Receipt {
	b.t.Helper()
	res, err := b.recordReceipt().Handle(b.ctx, command.RecordReceiptCommand{TenantID: b.tid, By: b.actor, Author: creditapplication.Author{MembershipID: b.actor},
		CustomerLeadID: lead, AmountPaise: amount, Method: string(payment.MethodNEFT), ReceivedOn: day})
	require.NoError(b.t, err)
	return b.receiptOf(res.ReceiptID)
}

// Every kind of credit a customer holds, written by the real commands, and nothing else (plan 2 Task 14): a receipt on
// account, what a receipt has left once part of it was applied, a token released by its cancelled order, an opening
// credit and an overpaid invoice. A receipt applied whole, a cancelled receipt, a token pending or held for its order,
// a token applied at its invoice and an opening bill that owes are no credit. Each credit reads its number (RCT-0001,
// the opening's own, the invoice's), the date an application of it is checked against (received_on, the bill date, the
// invoice's business day) and what it holds; oldest date first; the sum is the customer's credit to apply
// (orders.customer_credit_to_apply_paise).
func TestCustomerCredits_EveryKindOfCredit(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	_, inv := b.invoicedAndOpen(lead) // its token applied at the invoice: no credit

	advance := b.recordOnAccount(lead, 5_000, date(t, "2026-06-01"))
	left := b.receiptOf(b.receiptWith(lead, 10_000, inv, 6_000)) // 4,000 left on account
	whole := b.receiptWith(lead, 3_000, inv, 3_000)              // applied whole
	gone := b.recordOnAccount(lead, 2_000, date(t, "2026-06-02"))
	require.NoError(t, b.cancelReceipt(b.tx).Handle(b.ctx, command.CancelReceiptCommand{TenantID: b.tid, By: b.actor,
		Author: creditapplication.Author{MembershipID: b.actor}, ReceiptID: gone.ID(), Reason: "entered twice", CanRefund: true}))
	b.tokenReceipt(b.newOrder(lead), 7_000) // pending for its order
	b.heldOn(b.newOrder(lead), 8_000)       // held for its order
	cancelled := b.newOrder(lead)           // released: the order was cancelled while its token was pending
	token := b.tokenReceipt(cancelled, 9_000)
	require.NoError(t, b.cancelOrder(b.tx, cancelled, order.MoneyKeepAsAdvance, nil))
	// drain the outbox of what came before, so the refusal read below is the one this token's acceptance writes
	_ = ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)
	b.acceptToken(cancelled, token)
	refused := ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)
	require.Len(t, refused, 1)
	require.NoError(t, command.NewReleaseEarmarkHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), time.Now).Handle(b.ctx, command.ReleaseEarmarkCommand{
		TenantID: b.tid, OrderID: cancelled.ID(), ReceiptID: token, Reason: receipt.ReleaseReason(refused[0].Reason)}))
	require.Equal(t, receipt.EarmarkPending, b.receiptOf(token).Earmark(), "the order's refusal leaves it to the cancel's settlement")
	b.settle(b.cancelledStep(cancelled)) // kept as an advance: the settlement releases it
	released := b.receiptOf(token)
	require.Equal(t, receipt.EarmarkReleased, released.Earmark())
	opening := postOnAccount(t, b, lead, -2_500)   // OA-1, billed 2026-04-01
	owes := postOpening(t, b, lead, "OB-1", 4_000) // owes: no credit
	paidOrder, paid := b.invoicedAndOpen(lead)
	billed := b.receivableOf(paid.ID().String()).outstanding
	require.NoError(t, b.clearCheque(b.tx).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: b.chequeOf(lead, true, billed, paidOrder),
		By: b.actor}))
	_, err := b.mintCreditNote(b.tx).Handle(b.ctx, b.creditNoteOn(paid))
	require.NoError(t, err)
	overpaid := -b.receivableOf(paid.ID().String()).outstanding
	require.Positive(t, overpaid, "the paid invoice's credit note leaves it owing less than nothing")

	want := []query.CustomerCredit{
		{SourceKind: creditapplication.SourceReceipt, SourceID: advance.ID().String(), Number: advance.Number(), Date: date(t, "2026-06-01"), AvailablePaise: 5_000},
		{SourceKind: creditapplication.SourceReceipt, SourceID: left.ID().String(), Number: left.Number(), Date: left.ReceivedOn(), AvailablePaise: 4_000},
		{SourceKind: creditapplication.SourceReceipt, SourceID: released.ID().String(), Number: released.Number(), Date: released.ReceivedOn(),
			AvailablePaise: 9_000},
		{SourceKind: creditapplication.SourceOpening, SourceID: opening, Number: "OA-1", Date: date(t, "2026-04-01"), AvailablePaise: 2_500},
		{SourceKind: creditapplication.SourceInvoice, SourceID: paid.ID().String(), Number: paid.Number().String(),
			Date: expiry.BusinessDay(paid.IssuedAt(), 330), IssuedAt: paid.IssuedAt(), AvailablePaise: overpaid},
	}
	slices.SortFunc(want, func(x, y query.CustomerCredit) int {
		return cmp.Or(x.Date.Compare(y.Date), cmp.Compare(x.SourceID, y.SourceID))
	})
	got := b.customerCredits(lead)
	for i := range got.Credits {
		got.Credits[i].IssuedAt = got.Credits[i].IssuedAt.UTC().Truncate(time.Microsecond)
	}
	want[slices.IndexFunc(want, func(c query.CustomerCredit) bool { return c.SourceKind == creditapplication.SourceInvoice })].IssuedAt =
		paid.IssuedAt().UTC().Truncate(time.Microsecond)
	require.Equal(t, want, got.Credits)
	require.Equal(t, int64(5_000+4_000+9_000+2_500)+overpaid, got.CreditToApplyPaise)
	require.Equal(t, b.creditToApply(lead), got.CreditToApplyPaise, "the customer's credit to apply")
	for _, none := range []string{whole.String(), gone.ID().String(), owes, inv.ID().String()} {
		require.False(t, slices.ContainsFunc(got.Credits, func(c query.CustomerCredit) bool { return c.SourceID == none }), "%s holds no credit", none)
	}

	require.Empty(t, b.customerCredits(uuid.NewString()).Credits, "a customer with no money")
}

// The credit-application lists on real books, each by its filter: a customer's entries, one source's and one
// target's, newest first, an application undone naming its reversal and the reversal the application it undoes, with
// the reason and the author (a member, or LeadKart support); the numbers are the documents' as people know them (the
// receipt's RCT-0001, the opening's own, the invoice's). A page of one names the next.
func TestCreditApplicationLists_OnRealBooks(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	_, inv := b.invoicedAndOpen(lead)
	opening := postOnAccount(t, b, lead, -2_500)
	bill := postOpening(t, b, lead, "OB-7", 4_000)
	rct := b.receiptOf(b.receiptWith(lead, 10_000, inv, 6_000))
	_, err := b.applyCredit(b.tx).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
		PartyID: lead, SourceKind: creditapplication.SourceOpening, SourceID: opening,
		Lines: []creditapplication.Line{{TargetKind: creditapplication.TargetOpening, TargetID: bill, AmountPaise: 1_000}}})
	require.NoError(t, err)
	undone := b.onlyLiveApplication(rct.ID())
	_, err = b.reverseApplication(b.tx).Handle(b.ctx, command.ReverseCreditApplicationCommand{TenantID: b.tid,
		Author: creditapplication.Author{OperatorPersonID: uuid.NewString()}, ApplicationID: undone.ID(), Reason: "wrong bill"})
	require.NoError(t, err)

	h := query.NewListCreditApplicationsHandler(adapters.NewCreditReader(b.pool, b.tx), b.receipts(), adapters.NewCreditBalances(b.pool, b.tx), everyLead{})
	page := func(f query.CreditApplicationFilter, size int) pagination.Page[query.CreditApplicationRow] {
		t.Helper()
		got, err := h.Handle(b.ctx, query.ListCreditApplicationsQuery{TenantID: b.tid, Filter: f, PageSize: size, Scope: leadscope.All()})
		require.NoError(t, err)
		return got
	}
	list := func(f query.CreditApplicationFilter) []query.CreditApplicationRow {
		t.Helper()
		got := page(f, 10)
		require.False(t, got.HasMore)
		return got.Items
	}
	party := list(query.CreditApplicationFilter{PartyID: lead})
	require.Len(t, party, 4, "the token's application at the invoice, the receipt's, its reversal, the opening credit's")
	for i := 1; i < len(party); i++ {
		require.False(t, party[i].CreatedAt.After(party[i-1].CreatedAt), "newest first")
	}
	byID := map[string]query.CreditApplicationRow{}
	for _, r := range party {
		byID[r.ID] = r
	}
	app, rev := byID[undone.ID().String()], byID[byID[undone.ID().String()].ReversedByID]
	require.Equal(t, query.CreditApplicationRow{ID: undone.ID().String(), PartyID: lead, SourceKind: creditapplication.SourceReceipt, SourceID: rct.ID().String(),
		SourceNumber: rct.Number(), TargetKind: creditapplication.TargetInvoice, TargetID: inv.ID().String(), TargetNumber: inv.Number().String(),
		AmountPaise: 6_000, AppliedOn: undone.AppliedOn(), ReversedByID: rev.ID, CreatedAt: app.CreatedAt, Author: creditapplication.Author{MembershipID: b.actor}}, app)
	require.Equal(t, app.ID, rev.ReversesID)
	require.Equal(t, "wrong bill", rev.Reason)
	require.NotEmpty(t, rev.Author.OperatorPersonID, "written by LeadKart support")
	require.Equal(t, []string{rct.Number(), inv.Number().String()}, []string{rev.SourceNumber, rev.TargetNumber})

	source := list(query.CreditApplicationFilter{SourceID: opening})
	require.Len(t, source, 1)
	require.Equal(t, []string{"OA-1", "OB-7", bill}, []string{source[0].SourceNumber, source[0].TargetNumber, source[0].TargetID})
	target := list(query.CreditApplicationFilter{TargetID: inv.ID().String()})
	require.Len(t, target, 3, "the token's application, the receipt's and its reversal")
	first := page(query.CreditApplicationFilter{TargetID: inv.ID().String()}, 1)
	require.Equal(t, []string{target[0].ID}, []string{first.Items[0].ID}, "a page of one is the newest")
	require.True(t, first.HasMore)
	cursor, err := pagination.Decode(first.NextCursor, pagination.BindTenant(pagination.ListOrdersCreditApplications, b.tid))
	require.NoError(t, err)
	next, err := h.Handle(b.ctx, query.ListCreditApplicationsQuery{TenantID: b.tid, Filter: query.CreditApplicationFilter{TargetID: inv.ID().String()},
		Cursor: cursor, PageSize: 1, Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, []string{target[1].ID}, []string{next.Items[0].ID}, "the next page")
}
