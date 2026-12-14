//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — undoing credit (a reversal, a payment's cancellation) in one locked transaction on real
// Postgres under RLS: two undoings of one application queue on its source's row lock and write one reversal.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// reverseCredit is the reversal handler over the real adapters, its transactions run by uow.
func (b openingBooks) reverseCredit(uow pg.TenantUnitOfWork) command.ReverseCreditApplicationHandler {
	pool := purchasePool(b.t)
	return command.NewReverseCreditApplicationHandler(uow, adapters.NewCreditApplicationRepository(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx),
		adapters.NewBillRepository(pool, b.tx), b.openings, adapters.NewDebitNoteRepository(pool, b.tx), time.Now, newApplicationID)
}

// cancelPayment is the cancellation handler over the real adapters, its transactions run by uow.
func (b openingBooks) cancelPayment(uow pg.TenantUnitOfWork) command.CancelPaymentHandler {
	pool := purchasePool(b.t)
	return command.NewCancelPaymentHandler(uow, adapters.NewCreditApplicationRepository(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx),
		adapters.NewBillRepository(pool, b.tx), b.openings, time.Now, newApplicationID)
}

func (b openingBooks) reverseCmd(id creditapplication.ID, reason string) command.ReverseCreditApplicationCommand {
	return command.ReverseCreditApplicationCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor}, ApplicationID: id,
		Reason: reason, Today: creditDay}
}

func (b openingBooks) cancelCmd(p payment.ID, reason string) command.CancelPaymentCommand {
	return command.CancelPaymentCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor}, PaymentID: p, Reason: reason,
		Today: creditDay}
}

// appliedTo applies payment p to each bill (amounts in order) and answers the applications, one per bill.
func (b openingBooks) appliedTo(p payment.ID, bills []bill.ID, amounts ...int64) []creditapplication.ID {
	b.t.Helper()
	lines := make([]creditapplication.Line, len(bills))
	for i, id := range bills {
		lines[i] = creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: id.String(), AmountPaise: amounts[i]}
	}
	require.NoError(b.t, b.applyCredit(b.tx).Handle(b.t.Context(), b.applyPayment(p, lines...)))
	live, err := adapters.NewCreditApplicationRepository(purchasePool(b.t), b.tx).ListLiveBySource(b.t.Context(), b.tid, p.String())
	require.NoError(b.t, err)
	out := make([]creditapplication.ID, len(bills))
	for i, id := range bills {
		for _, a := range live {
			if a.TargetID() == id.String() {
				out[i] = a.ID()
			}
		}
		require.NotEmpty(b.t, out[i], "the application to bill %s", id)
	}
	return out
}

// race runs first in a transaction held open once its work is done, then second, which must queue on the payment's
// row lock (as Postgres reports it); it releases first and answers both outcomes.
func race(ctx context.Context, t *testing.T, b openingBooks, first func(pg.TenantUnitOfWork) error, second func(pg.TenantUnitOfWork) error) (error, error) {
	t.Helper()
	holder, release := make(chan uint32, 1), make(chan struct{})
	firstDone := make(chan error, 1)
	go func() { firstDone <- first(holdingUoW{tx: b.tx, holder: holder, release: release}) }()
	var pid uint32
	select {
	case pid = <-holder:
	case err := <-firstDone:
		t.Fatalf("the first writer ended before holding its locks: %v", err)
	}
	proceeded := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		err := second(b.tx)
		close(proceeded)
		secondDone <- err
	}()
	if err := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(), "%purchase.supplier_payments%FOR UPDATE%", pid, proceeded); err != nil {
		close(release)
		t.Fatalf("the second writer must queue behind the first's lock on the payment: %v", err)
	}
	close(release)
	return <-firstDone, <-secondDone
}

// F8: two reversals of one application at once. The second queues on the payment's row lock, reads the application
// again under it and is refused already_reversed (never invalid_payment); the bill's outstanding is raised once and
// the payment's money on account restored once.
func TestReverseCreditApplication_RacingReversalsWriteOne(t *testing.T) {
	b := newOpeningBooks(t)
	ctx := t.Context()
	p := b.paidAdvance(10_000)
	owed := b.billOwing(1, 8_000)
	app := b.appliedTo(p, []bill.ID{owed}, 6_000)[0]
	reverse := func(reason string) func(pg.TenantUnitOfWork) error {
		return func(uow pg.TenantUnitOfWork) error {
			_, err := b.reverseCredit(uow).Handle(ctx, b.reverseCmd(app, reason))
			return err
		}
	}

	first, second := race(ctx, t, b, reverse("the first"), reverse("the second"))
	require.NoError(t, first)
	require.ErrorIs(t, second, creditapplication.ErrAlreadyReversed)

	require.Equal(t, int64(8_000), b.owed(owed), "raised once")
	require.Equal(t, int64(10_000), b.onAccountOf(p), "restored once")
	got, err := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx).GetByID(ctx, b.tid, app)
	require.NoError(t, err)
	require.NotEmpty(t, got.ReversedByID())
	events := creditEventsOf[integrationevents.CreditApplicationReversedV1](t, b.tid)
	require.Len(t, events, 1)
	require.Equal(t, "the first", events[0].Reason)
}

// A reversal of one of a payment's applications races the payment's cancellation, in either order. They queue on the
// payment's row lock; the application gets one reversal, and the payment ends cancelled with all its money on
// account and its bills owing what they owed.
func TestReverseCreditApplication_RacingACancellationWritesOne(t *testing.T) {
	for _, tc := range []struct {
		name string
		// reversalFirst holds the reversal's transaction open while the cancellation queues; else the other way
		reversalFirst bool
	}{
		{name: "the reversal first", reversalFirst: true},
		{name: "the cancellation first"},
	} {
		// arch-test:serial — integration tests on the shared container are serial (TD1b); each case races its own writers
		t.Run(tc.name, func(t *testing.T) {
			b := newOpeningBooks(t)
			ctx := t.Context()
			p := b.paidAdvance(10_000)
			b1, b2 := b.billOwing(1, 5_000), b.billOwing(2, 5_000)
			apps := b.appliedTo(p, []bill.ID{b1, b2}, 3_000, 2_000)
			reverse := func(uow pg.TenantUnitOfWork) error {
				_, err := b.reverseCredit(uow).Handle(ctx, b.reverseCmd(apps[0], "wrong bill"))
				return err
			}
			cancel := func(uow pg.TenantUnitOfWork) error { return b.cancelPayment(uow).Handle(ctx, b.cancelCmd(p, "keyed twice")) }

			if tc.reversalFirst {
				reversed, cancelled := race(ctx, t, b, reverse, cancel)
				require.NoError(t, reversed)
				require.NoError(t, cancelled, "the cancellation reverses only what is still live")
			} else {
				cancelled, reversed := race(ctx, t, b, cancel, reverse)
				require.NoError(t, cancelled)
				require.ErrorIs(t, reversed, creditapplication.ErrAlreadyReversed)
			}

			events := creditEventsOf[integrationevents.CreditApplicationReversedV1](t, b.tid)
			require.Len(t, events, 2, "one reversal per application")
			reversedApps := []string{events[0].ApplicationID.String(), events[1].ApplicationID.String()}
			require.ElementsMatch(t, []string{apps[0].String(), apps[1].String()}, reversedApps)
			got, err := adapters.NewPaymentRepository(purchasePool(t), b.tx).GetByID(ctx, b.tid, p)
			require.NoError(t, err)
			require.NotNil(t, got.CancelledAt())
			require.Equal(t, int64(10_000), got.OnAccountPaise())
			require.Equal(t, int64(5_000), b.owed(b1))
			require.Equal(t, int64(5_000), b.owed(b2))
			require.Len(t, creditEventsOf[integrationevents.PaymentCancelledV1](t, b.tid), 1)
		})
	}
}

// A refused cancellation (a blank reason, found after the applications gave their money back) writes nothing: the
// payment, its bills, the applications and the outbox stay as they were (the transaction rolls back).
func TestCancelPayment_RefusalWritesNothing(t *testing.T) {
	b := newOpeningBooks(t)
	ctx := t.Context()
	p := b.paidAdvance(10_000)
	owed := b.billOwing(1, 5_000)
	b.appliedTo(p, []bill.ID{owed}, 3_000)

	require.ErrorIs(t, b.cancelPayment(b.tx).Handle(ctx, b.cancelCmd(p, " ")), payment.ErrInvalid)

	require.Equal(t, int64(7_000), b.onAccountOf(p))
	require.Equal(t, int64(2_000), b.owed(owed))
	live, err := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx).ListLiveBySource(ctx, b.tid, p.String())
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Empty(t, creditEventsOf[integrationevents.CreditApplicationReversedV1](t, b.tid))
	require.Empty(t, creditEventsOf[integrationevents.PaymentCancelledV1](t, b.tid))
}
