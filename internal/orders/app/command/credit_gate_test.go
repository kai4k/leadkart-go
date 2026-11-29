package command_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// fakeRules is the company's credit rules, fixed.
type fakeRules struct{ rules command.CreditRules }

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

// confirmWithoutCredit is the confirm handler of a company with no credit rules (the gate off).
func confirmWithoutCredit(uow fakeUoW, orders order.Repository, enq command.OutboxEnqueuer) command.ConfirmOrderHandler {
	return command.NewConfirmOrderHandler(uow, orders, quotationtest.NewFakeRepository(), enq, customeraccounttest.NewFakeRepository(), customeraccounttest.NewFakeExposure(), creditOff(), now)
}

// tokenPaid drives quote → approve → token and returns the order of a fresh customer; its grand
// total is 106,200 paise (10 x 9,000 plus 18%... see sampleItem: 12% GST).
func tokenPaid(t *testing.T) (*ordertest.FakeRepository, tenant.ID, order.ID, membership.ID, string) {
	t.Helper()
	orders, _, tid, orderID, actor, lead := tokenPaidQuoted(t, nil)
	return orders, tid, orderID, actor, lead
}

// tokenPaidQuoted is [tokenPaid] for a quotation that asked for the given credit terms; it also returns
// the quotations the order was approved from.
func tokenPaidQuoted(t *testing.T, terms *int) (*ordertest.FakeRepository, *quotationtest.FakeRepository, tenant.ID, order.ID, membership.ID, string) {
	t.Helper()
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	ctx := t.Context()
	orders := ordertest.NewFakeRepository()
	lead := uuid.NewString()
	uow := fakeUoW{}
	numbers := documentnumbertest.NewFakeAllocator()
	quotes := quotationtest.NewFakeRepository()
	quoteID, err := command.NewCreateQuotationHandler(uow, quotes, numbers, now, qID).Handle(ctx, command.CreateQuotationCommand{
		TenantID: tid, CustomerLeadID: lead, Items: []command.CreateQuotationLineItem{sampleItem()}, CreatedByMembershipID: actor, CreditTermsDays: terms,
	})
	require.NoError(t, err)
	appr, err := command.NewApproveQuotationHandler(uow, quotes, orders, numbers, now, oID).Handle(ctx, command.ApproveQuotationCommand{
		TenantID: tid, QuotationID: quoteID, ApprovedByMembership: actor,
	})
	require.NoError(t, err)
	require.NoError(t, command.NewRecordTokenPaymentHandler(uow, orders, paymenttest.NewFakeRepository(), now, payID).Handle(ctx, command.RecordTokenPaymentCommand{
		TenantID: tid, OrderID: appr.OrderID, Method: "upi", AmountPaise: 25000, RecordedByMembership: actor,
	}))
	return orders, quotes, tid, appr.OrderID, actor, lead
}

func ptr[T any](v T) *T { return &v }

func TestConfirmOrder_CreditGate(t *testing.T) {
	t.Parallel()
	overdue := now().AddDate(0, 0, -10)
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
			name: "overdue holds", rules: creditOn(0, "block"), exposure: customeraccount.Exposure{ReceivablePaise: 10, OldestDueOn: &overdue},
			wantHold: []customeraccount.Reason{customeraccount.ReasonOverdue},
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
			name: "override without the permission is still a hold", rules: creditOn(100_000, "block"), exposure: customeraccount.Exposure{ReceivablePaise: 50_000},
			cmd:      func(c *command.ConfirmOrderCommand) { c.OverrideReason = "please" },
			wantHold: []customeraccount.Reason{customeraccount.ReasonOverLimit},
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
			orders, quotes, tid, orderID, actor, lead := tokenPaidQuoted(t, tc.quoted)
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
			h := command.NewConfirmOrderHandler(fakeUoW{}, orders, quotes, enq, accounts, exposure, tc.rules, now)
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
			require.Contains(t, exposure.Locked, lead, "the customer's credit lock is taken before the position is read")
		})
	}
}

func TestConfirmOrder_AnAlreadyConfirmedOrderIsNotJudgedAgain(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor, lead := tokenPaid(t)
	exposure := customeraccounttest.NewFakeExposure()
	h := command.NewConfirmOrderHandler(fakeUoW{}, orders, quotationtest.NewFakeRepository(), &fakeEnqueuer{}, customeraccounttest.NewFakeRepository(), exposure, creditOn(10_000_000, "block"), now)
	_, err := h.Handle(t.Context(), command.ConfirmOrderCommand{TenantID: tid, OrderID: orderID, ConfirmedByMembership: actor})
	require.NoError(t, err)
	exposure.ByLead[lead] = customeraccount.Exposure{ReceivablePaise: 1 << 40}
	_, err = h.Handle(t.Context(), command.ConfirmOrderCommand{TenantID: tid, OrderID: orderID, ConfirmedByMembership: actor})
	require.NoError(t, err, "a repeated confirm is a no-op, not a second judgement")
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
	a, err := accounts.Get(t.Context(), tid, lead)
	require.NoError(t, err)
	require.EqualValues(t, 1, a.Version())
	require.Equal(t, 45, *a.TermsDays())

	require.ErrorIs(t, set(0, nil), customeraccount.ErrVersionConflict, "a stale version is refused")
	require.ErrorIs(t, set(1, func(c *command.SetCustomerAccountCommand) { c.Reason = "" }), customeraccount.ErrInvalid)
	require.NoError(t, set(1, func(c *command.SetCustomerAccountCommand) { c.TermsDays, c.LimitPaise = nil, nil }))
	a, _ = accounts.Get(t.Context(), tid, lead)
	require.Nil(t, a.TermsDays(), "null restores the company default")
	require.EqualValues(t, 2, a.Version())
}
