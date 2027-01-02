package command_test

import (
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

// openingOwed posts what the company owed the supplier at the cut-over (negative: an advance paid).
func (w *world) openingOwed(sup supplier.ID, open int64) openingpayable.ID {
	w.t.Helper()
	kind, number := openingpayable.KindBill, "OLD-1"
	if open < 0 {
		kind, number = openingpayable.KindDifference, ""
	}
	o, err := openingpayable.New(openingpayable.NewInput{
		ID: openingpayable.ID(newID()), TenantID: w.tenantID, SupplierID: sup.String(), Kind: kind, Number: number,
		BillDate: fixedNow.AddDate(0, -2, 0), TermsDays: 30, OpenPaise: open, ImportID: newID(), Actor: w.actor, Now: fixedNow,
	})
	require.NoError(w.t, err)
	require.NoError(w.t, w.openings.AddMany(w.t.Context(), w.tenantID, []*openingpayable.OpeningPayable{o}))
	return o.ID()
}

// A payment sets money against an opening payable like a bill: it comes off what is owed, never more,
// never one of another supplier, never an advance the company paid (it owes nothing).
func TestRecordPaymentHandler_AllocatesToAnOpeningPayable(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed() // owes 210000
	op := w.openingOwed(sup, 50000)
	h := w.payHandler(0)

	out, err := h.Handle(t.Context(), w.pay(sup, 100000, payment.MethodNEFT,
		toOpening(op.String(), 30000), toBill(b.String(), 60000)))
	require.NoError(t, err)
	require.EqualValues(t, 20000, w.openings.Store[op].OutstandingPaise())
	require.EqualValues(t, 150000, w.bills.Bills[b].Outstanding())
	require.EqualValues(t, 10000, w.payments.Payments[out.PaymentID].OnAccountPaise())

	_, err = h.Handle(t.Context(), w.pay(sup, 20001, payment.MethodNEFT, toOpening(op.String(), 20001)))
	require.ErrorIs(t, err, openingpayable.ErrExceedsOutstanding)
	_, err = h.Handle(t.Context(), w.pay(sup, 10, payment.MethodNEFT, toOpening(newID(), 10)))
	require.ErrorIs(t, err, openingpayable.ErrNotFound)
	other := w.packingMaker("27")
	_, err = h.Handle(t.Context(), w.pay(other, 10, payment.MethodNEFT, toOpening(op.String(), 10)))
	requireLineError(t, err, 0, "target_id", creditapplication.ErrNotSameParty)
	advance := w.openingOwed(sup, -40000)
	_, err = h.Handle(t.Context(), w.pay(sup, 10, payment.MethodNEFT, toOpening(advance.String(), 10)))
	require.ErrorIs(t, err, creditapplication.ErrTargetNotOpen, "an advance paid owes nothing")
	// that a refusal writes no payment is TestRecordPayment_RefusalWritesNothing's to prove: the payment is written
	// before its lines are settled, and these fakes have no rollback (ruling F7)
}

// An on-account payment of the old books is a credit on the supplier's account: a source of credit, never a
// target; no payment is ever applied to it.
func TestRecordPaymentHandler_RefusesAnOnAccountEntry(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer("27AAAPL1234C1Z5")
	o, err := openingpayable.New(openingpayable.NewInput{
		ID: openingpayable.ID(newID()), TenantID: w.tenantID, SupplierID: sup.String(), Kind: openingpayable.KindOnAccount,
		BillDate: fixedNow.AddDate(0, -2, 0), OpenPaise: -40000, ImportID: newID(), Actor: w.actor, Now: fixedNow,
	})
	require.NoError(t, err)
	require.NoError(t, w.openings.AddMany(t.Context(), w.tenantID, []*openingpayable.OpeningPayable{o}))

	_, err = w.payHandler(0).Handle(t.Context(), w.pay(sup, 10, payment.MethodNEFT, toOpening(o.ID().String(), 10)))
	require.ErrorIs(t, err, creditapplication.ErrTargetNotOpen)
	// that a refusal writes no payment is TestRecordPayment_RefusalWritesNothing's to prove: the payment is written
	// before its lines are settled, and these fakes have no rollback (ruling F7)
	require.EqualValues(t, -40000, w.openings.Store[o.ID()].OutstandingPaise())
}

// Lane OA round 1: an opening bill imported without a number is completed in the product. Its number is
// filled once (a new version); a number already set is imported history, and a number the supplier's bill
// of that date holds is a clash.
func TestFillOpeningPayableNumberHandler_FillsABillsMissingNumberOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.packingMaker("27")
	post := func(number string) *openingpayable.OpeningPayable {
		o, err := openingpayable.New(openingpayable.NewInput{
			ID: openingpayable.ID(newID()), TenantID: w.tenantID, SupplierID: sup.String(), Kind: openingpayable.KindBill, Number: number,
			BillDate: fixedNow.AddDate(0, -2, 0), TermsDays: 30, OpenPaise: 50000, ImportID: newID(), Actor: w.actor, Now: fixedNow,
		})
		require.NoError(t, err)
		require.NoError(t, w.openings.AddMany(t.Context(), w.tenantID, []*openingpayable.OpeningPayable{o}))
		return o
	}
	held, gap := post("OLD-1"), post("")
	h := command.NewFillOpeningPayableNumberHandler(w.uow, w.money, w.openings, w.bills, func() time.Time { return fixedNow })
	fill := func(id openingpayable.ID, number string) error {
		return h.Handle(t.Context(), command.FillOpeningPayableNumberCommand{TenantID: w.tenantID, OpeningPayableID: id, Number: number})
	}

	require.ErrorIs(t, fill(gap.ID(), "OLD-1"), openingpayable.ErrDuplicate, "the supplier's bill of that date holds it")
	require.ErrorIs(t, fill(gap.ID(), " "), openingpayable.ErrInvalid)
	require.NoError(t, fill(gap.ID(), "OLD-2"))
	require.Equal(t, "OLD-2", w.openings.Store[gap.ID()].Number())
	version := w.openings.Store[gap.ID()].Version()
	require.NoError(t, fill(gap.ID(), "OLD-2"), "the same number again changes nothing")
	require.Equal(t, version, w.openings.Store[gap.ID()].Version())
	require.ErrorIs(t, fill(gap.ID(), "OLD-3"), completeness.ErrAlreadySet)
	require.ErrorIs(t, fill(held.ID(), "OLD-9"), completeness.ErrAlreadySet, "an imported number is history")
	require.ErrorIs(t, fill(openingpayable.ID(newID()), "OLD-4"), openingpayable.ErrNotFound)
}
