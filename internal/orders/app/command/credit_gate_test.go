package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
)

// fakeRules is the company's credit and advance rules, fixed (the zero advance asks for nothing).
type fakeRules struct {
	rules   command.CreditRules
	advance commercepolicy.Payment
}

func (f fakeRules) AdvanceRules(context.Context, tenant.ID) (commercepolicy.Payment, error) {
	return f.advance, nil
}

func (f fakeRules) CreditRules(context.Context, tenant.ID) (command.CreditRules, error) {
	return f.rules, nil
}

// creditOff is a company that has not turned credit on: the gate never holds.
func creditOff() fakeRules { return fakeRules{rules: command.CreditRules{DefaultTermsDays: 30}} }

func creditOn(limit int64, enforcement string) fakeRules {
	return fakeRules{rules: command.CreditRules{
		Enabled: true, Enforcement: enforcement, DefaultLimitPaise: limit, DefaultTermsDays: 30, BlockOnOverdue: true,
	}}
}

// std30 is the standard terms of a customer with no account at a company with 30-day default terms.
func std30() command.StandardTermsReader {
	return command.NewStandardTerms(customeraccounttest.NewFakeRepository(), creditOff())
}

// confirmWithoutCredit is the confirm handler of a company with no credit rules (the gate off).
func confirmWithoutCredit(uow fakeUoW, orders order.Repository, enq command.OutboxEnqueuer) command.ConfirmOrderHandler {
	return command.NewConfirmOrderHandler(uow, orders, quotationtest.NewFakeRepository(), paymenttest.NewFakeRepository(), receipttest.NewFakeRepository(), liveTokens{}, enq, customeraccounttest.NewFakeRepository(), customeraccounttest.NewFakeExposure(), creditOff(), now, uuid.NewString)
}

// tokenPaid drives quote → approve → token and returns the order of a fresh customer; its grand
// total is 94,500 paise (sampleItem: 10 x 9,000 plus 5% GST).
func tokenPaid(t *testing.T) (*ordertest.FakeRepository, tenant.ID, order.ID, membership.ID, string) {
	t.Helper()
	p := tokenPaidQuoted(t, nil)
	return p.orders, p.tid, p.orderID, p.actor, p.lead
}

// paidOrder is a token-paid order of a fresh customer, with the repositories it lives in.
type paidOrder struct {
	orders   *ordertest.FakeRepository
	quotes   *quotationtest.FakeRepository
	payments *paymenttest.FakeRepository
	receipts *receipttest.FakeRepository
	tid      tenant.ID
	orderID  order.ID
	actor    membership.ID
	lead     string
}

// tokenPaidQuoted is [tokenPaid] for a quotation that asked for the given credit terms (the order took a receipt's
// token).
func tokenPaidQuoted(t *testing.T, terms *int) paidOrder {
	t.Helper()
	p := paidOrder{
		orders: ordertest.NewFakeRepository(), quotes: quotationtest.NewFakeRepository(), payments: paymenttest.NewFakeRepository(), receipts: receipttest.NewFakeRepository(),
		tid: tenant.ID(uuid.NewString()), actor: membership.ID(uuid.NewString()), lead: uuid.NewString(),
	}
	ctx := t.Context()
	numbers := documentnumbertest.NewFakeAllocator()
	quoteID, err := newCreateQuote(p.quotes, numbers).Handle(ctx, command.CreateQuotationCommand{
		TenantID: p.tid, CustomerLeadID: p.lead, Items: []command.QuotationLine{sampleItem()}, CreatedByMembershipID: p.actor, CreditTermsDays: terms,
		CanManageCredit: true,
	})
	require.NoError(t, err)
	appr, err := newApproveQuote(p.quotes, p.orders, numbers).Handle(ctx, command.ApproveQuotationCommand{
		TenantID: p.tid, QuotationID: quoteID, ApprovedByMembership: p.actor,
	})
	require.NoError(t, err)
	heldToken(t, p.orders, p.receipts, p.tid, appr.OrderID, p.actor, 25_000)
	p.orderID = appr.OrderID
	return p
}

func ptr[T any](v T) *T { return &v }

func TestConfirmOrder_CreditGate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		rules      fakeRules
		exposure   customeraccount.Exposure
		account    *customeraccount.ChangeInput
		quoted     *int // the credit terms the quotation asked for
		cmd        func(*command.ConfirmOrderCommand)
		wantHold   []customeraccount.Reason
		wantWarn   []string
		wantErr    error
		wantTerms  int
		wantByOver bool
		wantCredit int64 // the credit to apply the hold answers
	}{
		{name: "credit off confirms", rules: creditOff(), exposure: customeraccount.Exposure{ReceivablePaise: 1 << 40}, wantTerms: 30},
		{name: "within the limit", rules: creditOn(1_000_000, "block"), exposure: customeraccount.Exposure{ReceivablePaise: 100}, wantTerms: 30},
		{
			name: "over the limit holds", rules: creditOn(100_000, "block"), exposure: customeraccount.Exposure{ReceivablePaise: 50_000},
			wantHold: []customeraccount.Reason{customeraccount.ReasonOverLimit},
		},
		{
			name: "unbilled orders count toward the limit", rules: creditOn(100_000, "block"), exposure: customeraccount.Exposure{UnbilledPaise: 50_000},
			wantHold: []customeraccount.Reason{customeraccount.ReasonOverLimit},
		},
		{
			// the order is 94,500 (10 x 9,000 + 5% GST) with a 25,000 token paid: 69,500 is the credit it
			// asks for, so a limit of 85,000 that the gross would break holds nothing (RCV-I5)
			name: "the gate judges what is still unpaid, not the gross", rules: creditOn(85_000, "block"), wantTerms: 30,
		},
		{
			name: "what is unpaid still counts", rules: creditOn(69_499, "block"),
			wantHold: []customeraccount.Reason{customeraccount.ReasonOverLimit},
		},
		{
			name: "overdue holds", rules: creditOn(0, "block"), exposure: customeraccount.Exposure{ReceivablePaise: 10, OverduePaise: 10},
			wantHold: []customeraccount.Reason{customeraccount.ReasonOverdue},
		},
		{
			// plan 2 Task 12: the credit to apply covers the overdue part; the hold is only for what is overdue beyond it
			name: "overdue covered by the credit to apply confirms", rules: creditOn(0, "block"),
			exposure: customeraccount.Exposure{ReceivablePaise: 10, OverduePaise: 10, CreditToApplyPaise: 10}, wantTerms: 30,
		},
		{
			name: "overdue beyond the credit to apply holds and answers the credit", rules: creditOn(0, "block"),
			exposure: customeraccount.Exposure{ReceivablePaise: 10, OverduePaise: 10, CreditToApplyPaise: 9},
			wantHold: []customeraccount.Reason{customeraccount.ReasonOverdue}, wantCredit: 9,
		},
		{
			// the limit is judged net: 90,000 owed less 30,000 of credit plus the 69,500 still unpaid of the order is 129,500
			name: "the limit is judged net of the credit to apply", rules: creditOn(129_500, "block"),
			exposure: customeraccount.Exposure{ReceivablePaise: 90_000, CreditToApplyPaise: 30_000}, wantTerms: 30,
		},
		{
			name: "warn mode confirms with warnings", rules: creditOn(100_000, "warn"), exposure: customeraccount.Exposure{ReceivablePaise: 50_000},
			wantWarn: []string{"over_limit"}, wantTerms: 30,
		},
		{
			name: "override with the permission confirms and is recorded", rules: creditOn(100_000, "block"), exposure: customeraccount.Exposure{ReceivablePaise: 50_000},
			cmd:       func(c *command.ConfirmOrderCommand) { c.OverrideReason = "owner approved"; c.CanOverride = true },
			wantTerms: 30, wantByOver: true,
		},
		{
			// asking to override without orders.credit.override is a 403, not a silent hold (RCV-M4)
			name: "override without the permission is refused", rules: creditOn(100_000, "block"), exposure: customeraccount.Exposure{ReceivablePaise: 50_000},
			cmd:     func(c *command.ConfirmOrderCommand) { c.OverrideReason = "please" },
			wantErr: command.ErrCreditOverrideDenied,
		},
		{
			name: "a manual hold stops a clean customer", rules: creditOn(0, "block"),
			account:  &customeraccount.ChangeInput{Hold: customeraccount.HoldOn, HoldReason: "disputed"},
			wantHold: []customeraccount.Reason{customeraccount.ReasonOnHold},
		},
		{
			name: "the customer's own terms are the order's terms", rules: creditOn(0, "block"),
			account: &customeraccount.ChangeInput{TermsDays: ptr(60), Hold: customeraccount.HoldAuto}, wantTerms: 60,
		},
		{
			name: "longer terms need credit.manage", rules: creditOff(),
			cmd: func(c *command.ConfirmOrderCommand) { c.TermsDays = ptr(90) }, wantErr: command.ErrTermsNeedManage,
		},
		{
			name: "longer terms with credit.manage are the order's terms", rules: creditOff(),
			cmd: func(c *command.ConfirmOrderCommand) { c.TermsDays = ptr(90); c.CanManageCredit = true }, wantTerms: 90,
		},
		{
			name: "shorter terms need nothing", rules: creditOff(),
			cmd: func(c *command.ConfirmOrderCommand) { c.TermsDays = ptr(15) }, wantTerms: 15,
		},
		{
			name: "the quotation's terms are carried to the order", rules: creditOff(), quoted: ptr(45),
			cmd: func(c *command.ConfirmOrderCommand) { c.CanManageCredit = true }, wantTerms: 45,
		},
		{
			name: "the quotation's longer terms need credit.manage at confirm", rules: creditOff(), quoted: ptr(45),
			wantErr: command.ErrTermsNeedManage,
		},
		{
			name: "the confirm's own terms beat the quotation's", rules: creditOff(), quoted: ptr(45),
			cmd: func(c *command.ConfirmOrderCommand) { c.TermsDays = ptr(10) }, wantTerms: 10,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := tokenPaidQuoted(t, tc.quoted)
			orders, quotes, tid, orderID, actor, lead := p.orders, p.quotes, p.tid, p.orderID, p.actor, p.lead
			accounts := customeraccounttest.NewFakeRepository()
			if tc.account != nil {
				in := *tc.account
				in.Reason, in.By, in.Now = "set up", actor, now()
				require.NoError(t, accounts.UpdateByID(t.Context(), tid, lead, -1, func(a *customeraccount.Account) (bool, error) {
					return true, a.Change(in)
				}))
			}
			exposure := customeraccounttest.NewFakeExposure()
			exposure.ByLead[lead] = tc.exposure
			enq := &fakeEnqueuer{}
			h := command.NewConfirmOrderHandler(fakeUoW{}, orders, quotes, p.payments, p.receipts, liveTokens{}, enq, accounts, exposure, tc.rules, now, uuid.NewString)
			cmd := command.ConfirmOrderCommand{TenantID: tid, OrderID: orderID, ConfirmedByMembership: actor}
			if tc.cmd != nil {
				tc.cmd(&cmd)
			}
			res, err := h.Handle(t.Context(), cmd)
			o, gerr := orders.GetByID(t.Context(), tid, orderID)
			require.NoError(t, gerr)
			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr)
				require.Equal(t, order.StateTokenPaid, o.State())
			case tc.wantHold != nil:
				var hold *command.CreditHoldError
				require.ErrorAs(t, err, &hold)
				require.Equal(t, tc.wantHold, hold.Reasons)
				require.Equal(t, tc.wantCredit, hold.CreditToApplyPaise)
				require.Equal(t, order.StateTokenPaid, o.State(), "a held confirm changes nothing")
				require.Empty(t, enq.events, "and publishes nothing")
			default:
				require.NoError(t, err)
				require.Equal(t, order.StateConfirmed, o.State())
				require.Equal(t, tc.wantWarn, res.CreditWarnings)
				require.NotNil(t, o.CreditTermsDays())
				require.Equal(t, tc.wantTerms, *o.CreditTermsDays())
				_, reason, at := o.CreditOverride()
				require.Equal(t, tc.wantByOver, reason != "" && at != nil)
			}
			require.Contains(t, exposure.Locked, lead, "the customer's money lock is taken before the position is read")
		})
	}
}

// The overdue part is asked for at the company's business day less its overdue grace days (plan 2 Task 12): the clock
// reads 2026-06-01 12:00 UTC, which is 2026-06-02 at a company 14 hours east, and 3 grace days put the cutoff on 2026-05-30.
func TestConfirmOrder_CreditGateAsksTheOverdueAtTheBusinessDayLessGrace(t *testing.T) {
	t.Parallel()
	p := tokenPaidQuoted(t, nil)
	rules := creditOn(0, "block")
	rules.rules.OverdueGraceDays, rules.rules.OffsetMinutes = 3, 14*60
	exposure := customeraccounttest.NewFakeExposure()
	h := command.NewConfirmOrderHandler(fakeUoW{}, p.orders, p.quotes, p.payments, p.receipts, liveTokens{}, &fakeEnqueuer{},
		customeraccounttest.NewFakeRepository(), exposure, rules, now, uuid.NewString)
	_, err := h.Handle(t.Context(), command.ConfirmOrderCommand{TenantID: p.tid, OrderID: p.orderID, ConfirmedByMembership: p.actor})
	require.NoError(t, err)
	require.Equal(t, []time.Time{time.Date(2026, 5, 30, 0, 0, 0, 0, time.UTC)}, exposure.OverdueBefore)
}

func TestConfirmOrder_AnAlreadyConfirmedOrderIsNotJudgedAgain(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor, lead := tokenPaid(t)
	exposure := customeraccounttest.NewFakeExposure()
	h := command.NewConfirmOrderHandler(fakeUoW{}, orders, quotationtest.NewFakeRepository(), paymenttest.NewFakeRepository(), receipttest.NewFakeRepository(), liveTokens{}, &fakeEnqueuer{}, customeraccounttest.NewFakeRepository(), exposure, creditOn(10_000_000, "block"), now, uuid.NewString)
	_, err := h.Handle(t.Context(), command.ConfirmOrderCommand{TenantID: tid, OrderID: orderID, ConfirmedByMembership: actor})
	require.NoError(t, err)
	exposure.ByLead[lead] = customeraccount.Exposure{ReceivablePaise: 1 << 40}
	_, err = h.Handle(t.Context(), command.ConfirmOrderCommand{TenantID: tid, OrderID: orderID, ConfirmedByMembership: actor})
	require.NoError(t, err, "a repeated confirm is a no-op, not a second judgement")
}

// Terms longer than the customer's standard are refused where they are typed, on the quotation, to a
// writer without orders.credit.manage (RCV-I11); a revision is whole, so leaving the terms out goes back
// to the standard (RCV-M12).
func TestQuotation_LongTermsNeedCreditManageAtTheQuotation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tid, actor, lead := tenant.ID(uuid.NewString()), membership.ID(uuid.NewString()), uuid.NewString()
	accounts := customeraccounttest.NewFakeRepository()
	require.NoError(t, accounts.UpdateByID(ctx, tid, lead, -1, func(a *customeraccount.Account) (bool, error) {
		return true, a.Change(customeraccount.ChangeInput{TermsDays: ptr(60), Hold: customeraccount.HoldAuto, Reason: "agreed", By: actor, Now: now()})
	}))
	standard := command.NewStandardTerms(accounts, creditOff())
	quotes := quotationtest.NewFakeRepository()
	catalog, policy := quotationtest.NewFakeCatalog(), quotationtest.Policy{}
	create := command.NewCreateQuotationHandler(fakeUoW{}, quotes, documentnumbertest.NewFakeAllocator(), catalog, policy, quotationtest.SupplyStates{}, standard, now, qID)
	revise := command.NewReviseQuotationHandler(fakeUoW{}, quotes, approvaltest.NewFakeRepository(), catalog, policy, quotationtest.SupplyStates{}, standard, now)
	quote := func(terms *int, canManage bool) (quotation.ID, error) {
		return create.Handle(ctx, command.CreateQuotationCommand{
			TenantID: tid, CustomerLeadID: lead, Items: []command.QuotationLine{sampleItem()}, CreatedByMembershipID: actor,
			CreditTermsDays: terms, CanManageCredit: canManage,
		})
	}
	_, err := quote(ptr(90), false)
	require.ErrorIs(t, err, command.ErrTermsNeedManage, "a rep cannot quote terms beyond the customer's 60 days")
	_, err = quote(ptr(60), false)
	require.NoError(t, err, "the customer's own standard needs nothing")
	id, err := quote(ptr(90), true)
	require.NoError(t, err, "an accounts head may")

	rev := func(terms *int, canManage bool) error {
		return revise.Handle(ctx, command.ReviseQuotationCommand{
			TenantID: tid, QuotationID: id, CustomerLeadID: lead, Items: []command.QuotationLine{sampleItem()}, RevisedByMembership: actor,
			CreditTermsDays: terms, CanManageCredit: canManage,
		})
	}
	require.ErrorIs(t, rev(ptr(120), false), command.ErrTermsNeedManage)
	require.NoError(t, rev(nil, false))
	q, err := quotes.GetByID(ctx, tid, id)
	require.NoError(t, err)
	require.Nil(t, q.CreditTermsDays(), "a revision without terms goes back to the standard")
}

func TestSetCustomerAccount(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	lead := uuid.NewString()
	actor := membership.ID(uuid.NewString())
	accounts := customeraccounttest.NewFakeRepository()
	h := command.NewSetCustomerAccountHandler(fakeUoW{}, accounts, now)
	set := func(expected int64, mut func(*command.SetCustomerAccountCommand)) error {
		cmd := command.SetCustomerAccountCommand{
			TenantID: tid, CustomerLeadID: lead, TermsDays: ptr(45), LimitPaise: ptr(int64(500_000)), Hold: customeraccount.HoldAuto,
			Reason: "agreed with the owner", ExpectedVersion: expected, By: actor,
		}
		if mut != nil {
			mut(&cmd)
		}
		return h.Handle(t.Context(), cmd)
	}
	require.NoError(t, set(0, nil))
	a, err := accounts.GetByID(t.Context(), tid, lead)
	require.NoError(t, err)
	require.EqualValues(t, 1, a.Version())
	require.Equal(t, 45, *a.TermsDays())

	require.ErrorIs(t, set(0, nil), customeraccount.ErrVersionConflict, "a stale version is refused")
	require.ErrorIs(t, set(1, func(c *command.SetCustomerAccountCommand) { c.Reason = "" }), customeraccount.ErrInvalid)
	require.NoError(t, set(1, func(c *command.SetCustomerAccountCommand) { c.TermsDays, c.LimitPaise = nil, nil }))
	a, _ = accounts.GetByID(t.Context(), tid, lead)
	require.Nil(t, a.TermsDays(), "null restores the company default")
	require.EqualValues(t, 2, a.Version())
}
