package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque/chequetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip/depositsliptest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

type chequeRig struct {
	tid      tenant.ID
	actor    membership.ID
	lead     string
	orderID  order.ID
	orders   *ordertest.FakeRepository
	cheques  *chequetest.FakeRepository
	payments *paymenttest.FakeRepository
	slips    *depositsliptest.FakeRepository
	today    time.Time
	record   command.RecordChequeHandler
	deposit  command.DepositChequeHandler
	clear    command.ClearChequeHandler
	bounce   command.BounceChequeHandler
	// represent takes a bounced cheque back into hand
	represent command.RepresentChequeHandler
}

func newChequeRig(t *testing.T) *chequeRig {
	t.Helper()
	r := &chequeRig{
		tid: tenant.ID(uuid.NewString()), actor: membership.ID(uuid.NewString()), lead: uuid.NewString(),
		orders: ordertest.NewFakeRepository(), cheques: chequetest.NewFakeRepository(), payments: paymenttest.NewFakeRepository(),
		slips: depositsliptest.NewFakeRepository(),
		today: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
	}
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: order.ID(uuid.NewString()), TenantID: r.tid,
		ApprovedQuotationID: quotation.ID(uuid.NewString()), CustomerLeadID: quotation.CustomerLeadID(r.lead),
		ConfirmedItems:        []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1, UnitMrpPaise: 100, UnitSalePaise: 100}},
		CreatedByMembershipID: r.actor, Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, r.orders.Add(t.Context(), o))
	r.orderID = o.ID()
	clock := func() time.Time { return r.today.Add(6 * time.Hour) }
	newID := func() cheque.ID { return cheque.ID(uuid.NewString()) }
	r.record = command.NewRecordChequeHandler(r.cheques, r.orders, terms30(), clock, newID)
	r.deposit = command.NewDepositChequeHandler(fakeUoW{}, r.cheques, r.slips, terms30(), clock)
	newPayID := func() payment.ID { return payment.ID(uuid.NewString()) }
	company := terms30()
	company.bounceCharge = 5000
	r.clear = command.NewClearChequeHandler(fakeUoW{}, r.cheques, r.payments, r.orders, terms30(), clock, newPayID)
	r.bounce = command.NewBounceChequeHandler(fakeUoW{}, r.cheques, r.payments, r.orders, company, clock, newPayID)
	r.represent = command.NewRepresentChequeHandler(r.cheques, terms30(), clock)
	return r
}

func (r *chequeRig) clock() func() time.Time {
	return func() time.Time { return r.today.Add(6 * time.Hour) }
}

func (r *chequeRig) newCmd(number string, alloc ...command.AllocationInput) command.RecordChequeCommand {
	return command.RecordChequeCommand{
		TenantID: r.tid, CustomerLeadID: r.lead, Number: number, DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos",
		AmountPaise: 100000, ChequeDate: r.today, Allocations: alloc, By: r.actor,
	}
}

func TestCheque_ClearanceWritesThePaymentsAndNothingBefore(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	id, err := r.record.Handle(t.Context(), r.newCmd("004521", command.AllocationInput{OrderID: r.orderID.String(), AmountPaise: 60000}))
	require.NoError(t, err)

	// recorded and deposited: still no money
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	got, err := r.payments.ListByOrder(t.Context(), r.tid, r.orderID)
	require.NoError(t, err)
	require.Empty(t, got, "a cheque in the bank is not yet received money")

	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}))
	got, err = r.payments.ListByOrder(t.Context(), r.tid, r.orderID)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.EqualValues(t, 60000, got[0].AmountPaise())
	require.Equal(t, payment.MethodCheque, got[0].Method())
	require.Equal(t, id.String(), got[0].ChequeID())

	c, err := r.cheques.GetByID(t.Context(), r.tid, id)
	require.NoError(t, err)
	require.Equal(t, cheque.StateCleared, c.State())
	require.ErrorIs(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}), cheque.ErrInvalidTransition, "clearing twice writes nothing more")
	got, _ = r.payments.ListByOrder(t.Context(), r.tid, r.orderID)
	require.Len(t, got, 1)
}

func TestCheque_BounceWritesNoPayment(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	id, err := r.record.Handle(t.Context(), r.newCmd("004522", command.AllocationInput{OrderID: r.orderID.String(), AmountPaise: 100000}))
	require.NoError(t, err)
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, By: r.actor}))
	got, _ := r.payments.ListByOrder(t.Context(), r.tid, r.orderID)
	require.Empty(t, got)
	c, _ := r.cheques.GetByID(t.Context(), r.tid, id)
	require.Equal(t, cheque.StateBounced, c.State())
	require.Equal(t, r.today, c.Returns()[0].MemoReceivedOn, "the memo date defaults to the business date")
	require.EqualValues(t, 5000, c.Returns()[0].CustomerChargePaise, "the customer charge defaults to the company's bounce charge")
}

func TestCheque_BounceChargeCanBeOverriddenIncludingToNothing(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	id, err := r.record.Handle(t.Context(), r.newCmd("004523"))
	require.NoError(t, err)
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	zero := int64(0)
	require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: id, Reason: cheque.ReasonTechnical, CustomerChargePaise: &zero, By: r.actor}))
	c, _ := r.cheques.GetByID(t.Context(), r.tid, id)
	require.Zero(t, c.Returns()[0].CustomerChargePaise, "an explicit 0 waives the charge")
}

// A return memo that arrives after the cheque cleared takes the money back: one cheque_return payment per
// allocation, for the presentation that cleared. The cheque can then be presented and cleared again, and
// the second clearance writes its own payments.
func TestCheque_BounceAfterClearanceReversesThePayments(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	id, err := r.record.Handle(t.Context(), r.newCmd("004524", command.AllocationInput{OrderID: r.orderID.String(), AmountPaise: 60000}))
	require.NoError(t, err)
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}))
	require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, By: r.actor}))

	got, err := r.payments.ListByOrder(t.Context(), r.tid, r.orderID)
	require.NoError(t, err)
	require.Len(t, got, 2)
	kinds := map[payment.Kind]int64{}
	for _, p := range got {
		kinds[p.Kind()] += p.AmountPaise()
		require.Equal(t, 1, p.ChequePresentation())
	}
	require.EqualValues(t, 60000, kinds[payment.KindToken], "the order had no token payment yet, so the cheque paid it")
	require.EqualValues(t, 60000, kinds[payment.KindChequeReturn], "the reversal is the same amount, positive, kind cheque_return")

	require.NoError(t, r.represent.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}))
	got, _ = r.payments.ListByOrder(t.Context(), r.tid, r.orderID)
	require.Len(t, got, 3, "the second clearance writes its own payment")
	second := 0
	for _, p := range got {
		if p.ChequePresentation() == 2 {
			second++
			require.Equal(t, payment.KindToken, p.Kind(), "the bounce took the token back, so the second clearance pays it again")
		}
	}
	require.Equal(t, 1, second)
}

// An allocation to an order with no token payment yet is a TOKEN payment: clearing the cheque moves the
// order from quotation_approved to token_paid, like the token route does.
func TestCheque_ClearingATokenChequeAdvancesTheOrder(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	id, err := r.record.Handle(t.Context(), r.newCmd("004525", command.AllocationInput{OrderID: r.orderID.String(), AmountPaise: 25000}))
	require.NoError(t, err)
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	o, _ := r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.Equal(t, order.StateQuotationApproved, o.State(), "a cheque in the bank does not pay the token")

	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}))
	o, _ = r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.Equal(t, order.StateTokenPaid, o.State())
	got, _ := r.payments.ListByOrder(t.Context(), r.tid, r.orderID)
	require.Len(t, got, 1)
	require.Equal(t, payment.KindToken, got[0].Kind())
}

// A TOKEN cheque that bounces after clearance takes the token back: the order leaves token_paid for
// quotation_approved, and clearing the re-presented cheque advances it again.
func TestCheque_TokenChequeBouncingAfterClearanceReopensTheToken(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	id, err := r.record.Handle(t.Context(), r.newCmd("004526", command.AllocationInput{OrderID: r.orderID.String(), AmountPaise: 25000}))
	require.NoError(t, err)
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}))
	o, _ := r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.Equal(t, order.StateTokenPaid, o.State())

	require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, By: r.actor}))
	o, _ = r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.Equal(t, order.StateQuotationApproved, o.State(), "the token was taken back")

	require.NoError(t, r.represent.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}))
	o, _ = r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.Equal(t, order.StateTokenPaid, o.State(), "the second clearance pays the token again")
}

// A cheque that paid the balance of an order already past its token leaves the order's state alone.
func TestCheque_BalanceChequeBouncingAfterClearanceKeepsTheOrderState(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(x *order.Order) (bool, error) {
		if err := x.RecordTokenPayment(r.actor, now()); err != nil {
			return false, err
		}
		return true, x.Confirm(r.actor, now())
	}))
	id, err := r.record.Handle(t.Context(), r.newCmd("004527", command.AllocationInput{OrderID: r.orderID.String(), AmountPaise: 25000}))
	require.NoError(t, err)
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}))
	require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, By: r.actor}))
	got, _ := r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.NotEqual(t, order.StateQuotationApproved, got.State())
}

func (r *chequeRig) addOrder(t *testing.T) order.ID {
	t.Helper()
	o, err := order.New(order.NewInput{NumberSeq: 2, ID: order.ID(uuid.NewString()), TenantID: r.tid,
		ApprovedQuotationID: quotation.ID(uuid.NewString()), CustomerLeadID: quotation.CustomerLeadID(r.lead),
		ConfirmedItems:        []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1, UnitMrpPaise: 100, UnitSalePaise: 100}},
		CreatedByMembershipID: r.actor, Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, r.orders.Add(t.Context(), o))
	return o.ID()
}

// The unallocated rest of a CLEARED cheque can be allocated, and its payment is written at once: the
// money is in the bank (RCV-I1). The cleared line itself is fixed.
func TestCheque_ClearedRestIsAllocatedAndPaidAtOnce(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	id, err := r.record.Handle(t.Context(), r.newCmd("004550", command.AllocationInput{OrderID: r.orderID.String(), AmountPaise: 60000}))
	require.NoError(t, err)
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}))

	second := r.addOrder(t)
	other := membership.ID(uuid.NewString())
	set := command.NewSetChequeAllocationsHandler(fakeUoW{}, r.cheques, r.payments, r.orders, terms30(), r.clock(), func() payment.ID { return payment.ID(uuid.NewString()) })
	require.ErrorIs(t, set.Handle(t.Context(), command.SetChequeAllocationsCommand{TenantID: r.tid, ChequeID: id, By: other,
		Allocations: []command.AllocationInput{{OrderID: r.orderID.String(), AmountPaise: 50000}}}), cheque.ErrClearedLineFixed)
	require.NoError(t, set.Handle(t.Context(), command.SetChequeAllocationsCommand{TenantID: r.tid, ChequeID: id, By: other,
		Allocations: []command.AllocationInput{{OrderID: r.orderID.String(), AmountPaise: 60000}, {OrderID: second.String(), AmountPaise: 40000}}}))

	paid, err := r.payments.ListByOrder(t.Context(), r.tid, second)
	require.NoError(t, err)
	require.Len(t, paid, 1, "the new line's payment is written with the allocation")
	require.EqualValues(t, 40000, paid[0].AmountPaise())
	require.Equal(t, id.String(), paid[0].ChequeID())
	require.Equal(t, 1, paid[0].ChequePresentation())
	require.Equal(t, other, paid[0].RecordedByMembership())
	first, _ := r.payments.ListByOrder(t.Context(), r.tid, r.orderID)
	require.Len(t, first, 1, "the cleared line is not paid twice")
	c, _ := r.cheques.GetByID(t.Context(), r.tid, id)
	require.Zero(t, c.UnallocatedPaise())
}

// Several PDCs of one drawer are logged in one entry; a duplicate number refuses the whole series (RCV-I14).
func TestCheque_SeriesIsOneTransaction(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	series := command.NewRecordChequeSeriesHandler(fakeUoW{}, r.cheques, r.orders, terms30(), r.clock(), func() cheque.ID { return cheque.ID(uuid.NewString()) })
	cmd := func(numbers ...string) command.RecordChequeSeriesCommand {
		c := command.RecordChequeSeriesCommand{TenantID: r.tid, CustomerLeadID: r.lead, DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", By: r.actor}
		for i, n := range numbers {
			c.Cheques = append(c.Cheques, command.SeriesCheque{Number: n, ChequeDate: r.today.AddDate(0, i, 0), AmountPaise: 50000})
		}
		return c
	}
	res, err := series.Handle(t.Context(), cmd("200001", "200002", "200003"))
	require.NoError(t, err)
	ids := res.ChequeIDs
	require.Len(t, ids, 3)
	third, _ := r.cheques.GetByID(t.Context(), r.tid, ids[2])
	require.Equal(t, "200003", third.Number())
	require.True(t, third.IsPostDated(), "dated two months on")

	_, err = series.Handle(t.Context(), command.RecordChequeSeriesCommand{TenantID: r.tid, CustomerLeadID: r.lead})
	require.ErrorIs(t, err, cheque.ErrInvalid, "an empty series")
	withAlloc := cmd("200010")
	withAlloc.Cheques[0].Allocations = []command.AllocationInput{{OrderID: uuid.NewString(), AmountPaise: 1}}
	_, err = series.Handle(t.Context(), withAlloc)
	require.ErrorIs(t, err, command.ErrAllocationOrder)
}

// A cancelled order is owed nothing: a cheque cannot be allocated to it (RCV-M12).
func TestCheque_CancelledOrderCannotBeAllocated(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) {
		return true, o.Cancel("customer withdrew", r.actor, now())
	}))
	_, err := r.record.Handle(t.Context(), r.newCmd("004551", command.AllocationInput{OrderID: r.orderID.String(), AmountPaise: 1}))
	require.ErrorIs(t, err, command.ErrAllocationOrder)
}

// A date the client sends is never after the company's business day: a PDC cannot be deposited "on its
// date" ahead of time, and no memo, notice or settlement is dated tomorrow (RCV-I4).
func TestCheque_DatesAfterTheBusinessDayAreRefused(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	tomorrow := r.today.AddDate(0, 0, 1)

	future := r.newCmd("004540")
	future.ReceivedOn = tomorrow
	_, err := r.record.Handle(t.Context(), future)
	require.ErrorIs(t, err, command.ErrFutureDate, "received tomorrow")

	pdc := r.newCmd("004541")
	pdc.ChequeDate = tomorrow
	id, err := r.record.Handle(t.Context(), pdc)
	require.NoError(t, err)
	require.ErrorIs(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id, On: tomorrow}), command.ErrFutureDate,
		"a PDC deposited 'on its date' before that day comes")
	require.ErrorIs(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}), cheque.ErrNotDue)

	due, err := r.record.Handle(t.Context(), r.newCmd("004542"))
	require.NoError(t, err)
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: due}))
	require.ErrorIs(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: due, On: tomorrow, By: r.actor}), command.ErrFutureDate)
	require.ErrorIs(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: due, Reason: cheque.ReasonTechnical, MemoReceivedOn: tomorrow, By: r.actor}), command.ErrFutureDate,
		"a memo received tomorrow")
	charged := r.orderID.String() // the cheque pays no order: the charge is put on one of the customer's
	require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: due, Reason: cheque.ReasonInsufficientFunds, ChargedOrderID: charged, By: r.actor}))
	notice := command.NewChequeNoticeHandler(r.cheques, terms30(), r.clock())
	require.ErrorIs(t, notice.Handle(t.Context(), command.ChequeNoticeCommand{TenantID: r.tid, ChequeID: due, ServedOn: &tomorrow, By: r.actor}), command.ErrFutureDate,
		"served tomorrow")
	settle := command.NewSettleChequeHandler(r.cheques, terms30(), r.clock())
	require.ErrorIs(t, settle.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: due, On: tomorrow}), command.ErrFutureDate)
	c, _ := r.cheques.GetByID(t.Context(), r.tid, due)
	require.Nil(t, c.Returns()[0].NoticeServedOn, "a refused step changes nothing")
}

func TestCheque_RecordRules(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	_, err := r.record.Handle(t.Context(), r.newCmd("004530"))
	require.NoError(t, err)
	_, err = r.record.Handle(t.Context(), r.newCmd("004530"))
	require.ErrorIs(t, err, cheque.ErrDuplicate)

	_, err = r.record.Handle(t.Context(), r.newCmd("004531", command.AllocationInput{OrderID: uuid.NewString(), AmountPaise: 1}))
	require.ErrorIs(t, err, command.ErrAllocationOrder, "an order that does not exist")

	other := r.newCmd("004532", command.AllocationInput{OrderID: r.orderID.String(), AmountPaise: 1})
	other.CustomerLeadID = uuid.NewString()
	_, err = r.record.Handle(t.Context(), other)
	require.ErrorIs(t, err, command.ErrAllocationOrder, "another customer's order")

	post := r.newCmd("004533")
	post.ChequeDate = r.today.AddDate(0, 0, 30)
	id, err := r.record.Handle(t.Context(), post)
	require.NoError(t, err)
	require.ErrorIs(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}), cheque.ErrNotDue)
	c, _ := r.cheques.GetByID(t.Context(), r.tid, id)
	require.Equal(t, cheque.StateInHand, c.State(), "a refused deposit changes nothing")
}
