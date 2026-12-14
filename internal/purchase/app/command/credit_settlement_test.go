package command_test

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// lockLog records the order rows are locked in (their UpdateByID calls).
type lockLog struct{ locks []string }

type recordingPayments struct {
	payment.Repository
	log *lockLog
}

func (r recordingPayments) UpdateByID(ctx context.Context, tid tenant.ID, id payment.ID, fn func(*payment.Payment) (bool, error)) error {
	r.log.locks = append(r.log.locks, "payment "+id.String())
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

type recordingBills struct {
	bill.Repository
	log *lockLog
}

func (r recordingBills) UpdateByID(ctx context.Context, tid tenant.ID, id bill.ID, fn func(*bill.Bill) (bool, error)) error {
	r.log.locks = append(r.log.locks, "bill "+id.String())
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

type recordingOpenings struct {
	openingpayable.Repository
	log *lockLog
}

func (r recordingOpenings) UpdateByID(ctx context.Context, tid tenant.ID, id openingpayable.ID, fn func(*openingpayable.OpeningPayable) (bool, error)) error {
	r.log.locks = append(r.log.locks, "opening "+id.String())
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

// The source is locked first, then the targets in the one settlement order: the bills before the opening
// payables, each kind by id (bytewise), whatever order the request names them in.
func TestApplyCredit_LocksTargetsInSettlementOrder(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	ids := []string{newID(), newID(), newID()}
	slices.Sort(ids)
	// the opening has the smallest id: the kind ranks before the id
	o1 := w.openingOf(sup, openingpayable.KindBill, 9000, ids[0])
	b2 := w.openBillOf(sup, 9000, bill.ReviewOK, ids[1])
	b9 := w.openBillOf(sup, 9000, bill.ReviewOK, ids[2])
	p := w.advance(sup, 10000)
	log := &lockLog{}
	h := command.NewApplyCreditHandler(w.uow, w.apps, recordingPayments{w.payments, log}, recordingBills{w.bills, log},
		recordingOpenings{w.openings, log}, w.notes, clock, newAppID)

	require.NoError(t, h.Handle(t.Context(), w.applyCmd(sup, creditapplication.SourcePayment, p.String(),
		toOpening(o1.String(), 1000), toBill(b9.String(), 1000), toBill(b2.String(), 1000))))

	require.Equal(t, []string{"payment " + p.String(), "bill " + b2.String(), "bill " + b9.String(), "opening " + o1.String()}, log.locks)
}

// A credit opening (an on-account payment, or an entry imported below zero) holds credit by columns that never
// change, so it is never a target: named as one it is refused target_not_open from an unlocked read and never
// locked, ahead of its date (named with an applied_on before it, it still answers target_not_open). Only a row the
// request can use as a target joins the lock order after the source.
func TestApplyCredit_ACreditOpeningNamedAsATargetIsNeverLocked(t *testing.T) {
	t.Parallel()
	for name, kind := range map[string]openingpayable.Kind{
		"an on-account payment": openingpayable.KindOnAccount,
		"an opening advance":    openingpayable.KindBill,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup := newID()
			credit := w.openingOn(sup, kind, -3000, "", creditToday)
			b := w.openBillOf(sup, 9000, bill.ReviewOK, "")
			p := w.advance(sup, 10000)
			log := &lockLog{}
			h := command.NewApplyCreditHandler(w.uow, w.apps, recordingPayments{w.payments, log}, recordingBills{w.bills, log},
				recordingOpenings{w.openings, log}, w.notes, clock, newAppID)
			cmd := w.applyCmd(sup, creditapplication.SourcePayment, p.String(), toBill(b.String(), 1000), toOpening(credit.String(), 1000))
			cmd.AppliedOn = creditToday.AddDate(0, 0, -1) // before the credit's own date: the class answers first

			err := h.Handle(t.Context(), cmd)

			require.NotContains(t, log.locks, "opening "+credit.String(), "a credit opening is never locked as a target")
			requireLineError(t, err, 1, "target_id", creditapplication.ErrTargetNotOpen)
			require.Equal(t, []string{"payment " + p.String(), "bill " + b.String()}, log.locks)
		})
	}
}
