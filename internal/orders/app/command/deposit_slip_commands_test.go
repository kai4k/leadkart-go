package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip/depositsliptest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
)

type fakeBanks map[string]command.BankAccountInfo

func (f fakeBanks) BankAccount(_ context.Context, _ tenant.ID, id string) (command.BankAccountInfo, error) {
	b, ok := f[id]
	if !ok {
		return command.BankAccountInfo{}, command.ErrBankAccountNotFound
	}
	return b, nil
}

type slipRig struct {
	*chequeRig
	slips      *depositsliptest.FakeRepository
	create     command.CreateDepositSlipHandler
	set        command.SetDepositSlipChequesHandler
	depositAll command.DepositSlipHandler
	clearAll   command.ClearDepositSlipHandler
	bank       string
	closedBank string
}

func newSlipRig(t *testing.T) *slipRig {
	t.Helper()
	rig := newChequeRig(t)
	r := &slipRig{chequeRig: rig, slips: rig.slips, bank: uuid.NewString(), closedBank: uuid.NewString()}
	clock := func() time.Time { return r.today.Add(6 * time.Hour) }
	banks := fakeBanks{r.bank: {Label: "HDFC current, HDFC Bank, ****5678", Active: true}, r.closedBank: {Label: "Old account", Active: false}}
	r.create = command.NewCreateDepositSlipHandler(fakeUoW{}, &fakeMoneyLock{}, r.slips, r.cheques, banks, documentnumbertest.NewFakeAllocator(), clock, func() depositslip.ID { return depositslip.ID(uuid.NewString()) })
	r.set = command.NewSetDepositSlipChequesHandler(fakeUoW{}, &fakeMoneyLock{}, r.slips, r.cheques, clock)
	r.depositAll = command.NewDepositSlipHandler(fakeUoW{}, &fakeMoneyLock{}, r.slips, r.cheques, terms30(), clock)
	r.clearAll = command.NewClearDepositSlipHandler(fakeUoW{}, r.slips, r.clear)
	return r
}

func (r *slipRig) cheque(t *testing.T, number string, mod func(*command.RecordChequeCommand)) cheque.ID {
	t.Helper()
	cmd := r.newCmd(number)
	if mod != nil {
		mod(&cmd)
	}
	id, err := r.record.Handle(t.Context(), cmd)
	require.NoError(t, err)
	return id
}

func TestDepositSlip_MakeDepositAndClearAllButOne(t *testing.T) {
	t.Parallel()
	r := newSlipRig(t)
	a, b, c := r.cheque(t, "100001", nil), r.cheque(t, "100002", nil), r.cheque(t, "100003", nil)

	slipID, err := r.create.Handle(t.Context(), command.CreateDepositSlipCommand{
		TenantID: r.tid, BankAccountID: r.bank, ChequeIDs: []string{a.String(), b.String(), c.String(), a.String()}, By: r.actor,
	})
	require.NoError(t, err)
	s, err := r.slips.GetByID(t.Context(), r.tid, slipID)
	require.NoError(t, err)
	require.Equal(t, depositslip.StateDraft, s.State())
	require.EqualValues(t, 1, s.NumberSeq(), "DS-0001")
	require.Equal(t, "HDFC current, HDFC Bank, ****5678", s.BankLabel(), "the slip keeps the label it was made with")
	require.Len(t, s.Lines(), 3, "a cheque named twice is on the slip once")
	require.EqualValues(t, 300000, s.TotalPaise())

	// a draft can lose a cheque
	require.NoError(t, r.set.Handle(t.Context(), command.SetDepositSlipChequesCommand{TenantID: r.tid, SlipID: slipID, ChequeIDs: []string{a.String(), b.String()}}))
	s, _ = r.slips.GetByID(t.Context(), r.tid, slipID)
	require.Len(t, s.Lines(), 2)
	_, err = r.create.Handle(t.Context(), command.CreateDepositSlipCommand{TenantID: r.tid, BankAccountID: r.bank, ChequeIDs: []string{a.String()}, By: r.actor})
	require.ErrorIs(t, err, depositslip.ErrChequeOnOpenSlip, "a cheque is on one open slip at a time")

	require.NoError(t, r.depositAll.Handle(t.Context(), command.DepositSlipCommand{TenantID: r.tid, SlipID: slipID}))
	for _, id := range []cheque.ID{a, b} {
		got, _ := r.cheques.GetByID(t.Context(), r.tid, id)
		require.Equal(t, cheque.StateDeposited, got.State(), "depositing the slip deposits every cheque on it")
	}
	got, _ := r.cheques.GetByID(t.Context(), r.tid, c)
	require.Equal(t, cheque.StateInHand, got.State(), "the cheque taken off the slip stays in hand")
	require.ErrorIs(t, r.depositAll.Handle(t.Context(), command.DepositSlipCommand{TenantID: r.tid, SlipID: slipID}), depositslip.ErrNotDraft)
	require.ErrorIs(t, r.set.Handle(t.Context(), command.SetDepositSlipChequesCommand{TenantID: r.tid, SlipID: slipID, ChequeIDs: nil}), depositslip.ErrNotDraft)

	// clear the slip but cheque b
	require.NoError(t, r.clearAll.Handle(t.Context(), command.ClearDepositSlipCommand{TenantID: r.tid, SlipID: slipID, ExceptChequeIDs: []string{b.String()}, By: r.actor}))
	gotA, _ := r.cheques.GetByID(t.Context(), r.tid, a)
	gotB, _ := r.cheques.GetByID(t.Context(), r.tid, b)
	require.Equal(t, cheque.StateCleared, gotA.State())
	require.Equal(t, cheque.StateDeposited, gotB.State(), "the excepted cheque is left for the accountant to bounce or clear")
	// the accountant bounces b, then clears the whole slip again: nothing left to clear, nothing breaks
	// (it pays no order, so the company's bounce charge needs an order named, or is waived)
	require.ErrorIs(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: b, Reason: cheque.ReasonInsufficientFunds, By: r.actor}), cheque.ErrChargeNeedsOrder)
	waive := int64(0)
	require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: b, Reason: cheque.ReasonInsufficientFunds, CustomerChargePaise: &waive, By: r.actor}))
	require.NoError(t, r.clearAll.Handle(t.Context(), command.ClearDepositSlipCommand{TenantID: r.tid, SlipID: slipID, By: r.actor}))
	gotB, _ = r.cheques.GetByID(t.Context(), r.tid, b)
	require.Equal(t, cheque.StateBounced, gotB.State(), "a cheque that is no longer deposited is skipped, not cleared")
	paid, _ := r.payments.ListByOrder(t.Context(), r.tid, r.orderID)
	require.Empty(t, paid, "these cheques paid no order: clearing wrote no payment")

	require.ErrorIs(t, r.clearAll.Handle(t.Context(), command.ClearDepositSlipCommand{TenantID: r.tid, SlipID: slipID, ExceptChequeIDs: []string{c.String()}, By: r.actor}), command.ErrExceptNotOnSlip)
}

// A cheque on a draft slip is deposited or handed back with the slip, never on its own: alone it would
// leave the slip undepositable (RCV-I6). The refusal names the slip.
func TestDepositSlip_ACheckOnADraftIsNotDepositedOrHandedBackAlone(t *testing.T) {
	t.Parallel()
	r := newSlipRig(t)
	a := r.cheque(t, "100021", nil)
	_, err := r.create.Handle(t.Context(), command.CreateDepositSlipCommand{TenantID: r.tid, BankAccountID: r.bank, ChequeIDs: []string{a.String()}, By: r.actor})
	require.NoError(t, err)

	err = r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: a})
	require.ErrorIs(t, err, depositslip.ErrChequeOnOpenSlip)
	var onSlip *command.ChequeOnOpenSlipError
	require.ErrorAs(t, err, &onSlip)
	require.Equal(t, "DS-0001", onSlip.SlipNumber)
	handBack := command.NewReturnChequeHandler(fakeUoW{}, &fakeMoneyLock{}, r.cheques, r.slips, terms30(), r.clock())
	require.ErrorIs(t, handBack.Handle(t.Context(), command.ReturnChequeCommand{TenantID: r.tid, ChequeID: a, Reason: "paid by UPI"}), depositslip.ErrChequeOnOpenSlip)
	got, _ := r.cheques.GetByID(t.Context(), r.tid, a)
	require.Equal(t, cheque.StateInHand, got.State())
}

func TestDepositSlip_Refusals(t *testing.T) {
	t.Parallel()
	r := newSlipRig(t)
	a := r.cheque(t, "100011", nil)
	deposited := r.cheque(t, "100012", nil)
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: deposited}))

	_, err := r.create.Handle(t.Context(), command.CreateDepositSlipCommand{TenantID: r.tid, BankAccountID: uuid.NewString(), ChequeIDs: []string{a.String()}, By: r.actor})
	require.ErrorIs(t, err, command.ErrBankAccountNotFound)
	_, err = r.create.Handle(t.Context(), command.CreateDepositSlipCommand{TenantID: r.tid, BankAccountID: r.closedBank, ChequeIDs: []string{a.String()}, By: r.actor})
	require.ErrorIs(t, err, command.ErrBankAccountInactive)
	_, err = r.create.Handle(t.Context(), command.CreateDepositSlipCommand{TenantID: r.tid, BankAccountID: r.bank, ChequeIDs: []string{deposited.String()}, By: r.actor})
	require.ErrorIs(t, err, command.ErrChequeNotInHand, "only an in-hand cheque goes on a slip")
	_, err = r.create.Handle(t.Context(), command.CreateDepositSlipCommand{TenantID: r.tid, BankAccountID: r.bank, ChequeIDs: []string{uuid.NewString()}, By: r.actor})
	require.ErrorIs(t, err, cheque.ErrNotFound)

	// an empty slip cannot be made (it would use up a DS number and never be deposited), nor emptied (RCV-I17)
	_, err = r.create.Handle(t.Context(), command.CreateDepositSlipCommand{TenantID: r.tid, BankAccountID: r.bank, By: r.actor})
	require.ErrorIs(t, err, depositslip.ErrInvalid)
	one, err := r.create.Handle(t.Context(), command.CreateDepositSlipCommand{TenantID: r.tid, BankAccountID: r.bank, ChequeIDs: []string{a.String()}, By: r.actor})
	require.NoError(t, err)
	require.ErrorIs(t, r.set.Handle(t.Context(), command.SetDepositSlipChequesCommand{TenantID: r.tid, SlipID: one, ChequeIDs: nil}), depositslip.ErrInvalid)
	require.ErrorIs(t, r.depositAll.Handle(t.Context(), command.DepositSlipCommand{TenantID: r.tid, SlipID: depositslip.ID(uuid.NewString())}), depositslip.ErrNotFound)

	// a post-dated cheque cannot go to the bank before its date: the slip refuses
	post := r.cheque(t, "100013", func(c *command.RecordChequeCommand) { c.ChequeDate = r.today.AddDate(0, 0, 30) })
	slip, err := r.create.Handle(t.Context(), command.CreateDepositSlipCommand{TenantID: r.tid, BankAccountID: r.bank, ChequeIDs: []string{post.String()}, By: r.actor})
	require.NoError(t, err)
	require.ErrorIs(t, r.depositAll.Handle(t.Context(), command.DepositSlipCommand{TenantID: r.tid, SlipID: slip}), cheque.ErrNotDue)
}
