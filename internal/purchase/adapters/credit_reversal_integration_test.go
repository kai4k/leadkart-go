//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — undoing credit (a reversal, a payment's cancellation) in one locked transaction on real
// Postgres under RLS: two undoings of one application queue on its supplier's money lock and write one reversal.

package adapters_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// reverseCredit is the reversal handler over the real adapters, its transactions run by uow.
func (b openingBooks) reverseCredit(uow pg.TenantUnitOfWork) command.ReverseCreditApplicationHandler {
	pool := purchasePool(b.t)
	return command.NewReverseCreditApplicationHandler(uow, adapters.NewSupplierMoneyLock(pool), adapters.NewCreditApplicationRepository(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx),
		adapters.NewBillRepository(pool, b.tx), b.openings, adapters.NewDebitNoteRepository(pool, b.tx), time.Now, newApplicationID)
}

// cancelPayment is the cancellation handler over the real adapters, its transactions run by uow.
func (b openingBooks) cancelPayment(uow pg.TenantUnitOfWork) command.CancelPaymentHandler {
	pool := purchasePool(b.t)
	return command.NewCancelPaymentHandler(uow, adapters.NewSupplierMoneyLock(pool), adapters.NewCreditApplicationRepository(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx),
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

// race runs first in a transaction held open once its work is done, then second, which must queue on the supplier's
// money lock (as Postgres reports it); it releases first and answers both outcomes.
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
	if err := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), queuedOnMoneyLock, pid, proceeded); err != nil {
		close(release)
		t.Fatalf("the second writer must queue behind the first's lock on the supplier's money: %v", err)
	}
	close(release)
	return <-firstDone, <-secondDone
}

// F8: two reversals of one application at once. The second queues on the supplier's money lock, reads the application
// again under it and is refused already_reversed (never invalid_payment); the bill's outstanding is raised once and
// the payment's money on account restored once.
func TestReverseCreditApplication_RacingReversalsWriteOne(t *testing.T) {
	t.Parallel()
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
// supplier's money lock; the application gets one reversal, and the payment ends cancelled with all its money on
// account and its bills owing what they owed.
func TestReverseCreditApplication_RacingACancellationWritesOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// reversalFirst holds the reversal's transaction open while the cancellation queues; else the other way
		reversalFirst bool
	}{
		{name: "the reversal first", reversalFirst: true},
		{name: "the cancellation first"},
	} {
		// arch-test:serial — each case races its own writers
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
			cancel := func(uow pg.TenantUnitOfWork) error {
				return b.cancelPayment(uow).Handle(ctx, b.cancelCmd(p, "keyed twice"))
			}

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
	t.Parallel()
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

// tenantEventTypes is the event types of tid's purchase outbox rows, in outbox order.
func tenantEventTypes(t *testing.T, tid tenant.ID) []string {
	t.Helper()
	var out []string
	for _, r := range messagingtest.RowsForTopic(messagingtest.DrainOutbox(t.Context(), t, purchasePool(t)), integrationevents.Topic) {
		var claim struct {
			TenantID string `json:"tenant_id"`
		}
		require.NoError(t, json.Unmarshal(r.Message.Payload, &claim))
		if claim.TenantID == tid.String() {
			out = append(out, r.Message.Metadata.Get(messaging.HeaderEventType))
		}
	}
	return out
}

// A cancellation's facts reach the outbox in the order they happened: each bill owes again, each application is
// reversed, and only then is the payment cancelled (one payment write, its event drained last).
func TestCancelPayment_OutboxOrdersThePaymentLast(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	p := b.paidAdvance(10_000)
	b.appliedTo(p, []bill.ID{b.billOwing(1, 5_000), b.billOwing(2, 5_000)}, 3_000, 2_000)
	before := len(tenantEventTypes(t, b.tid))

	require.NoError(t, b.cancelPayment(b.tx).Handle(ctx, b.cancelCmd(p, "keyed twice")))

	billReversed, appReversed := integrationevents.BillPaymentReversedV1{}.Topic(), integrationevents.CreditApplicationReversedV1{}.Topic()
	require.Equal(t, []string{billReversed, billReversed, appReversed, appReversed, integrationevents.PaymentCancelledV1{}.Topic()},
		tenantEventTypes(t, b.tid)[before:])
}

// Reversing a debit note's application through the real adapters: the note holds its credit again and the bill's
// debit is put back (not a payment), both persisted.
func TestReverseCreditApplication_DebitNotePersists(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	notes := adapters.NewDebitNoteRepository(purchasePool(t), b.tx)
	note, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
		SupplierID: b.supplier.String(), Reason: debitnote.ReasonShort, Now: creditNow(),
		Lines: []debitnote.LineInput{{Description: "short supply", Qty: 1, RatePaise: 4_000, GSTRateBps: 0}}})
	require.NoError(t, err)
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return notes.Add(ctx, note) }))
	owed := b.billOwing(1, 8_000)
	// the note is dated today on the business clock, so the bound is a day past the wall clock
	tomorrow := time.Now().UTC().AddDate(0, 0, 1)
	require.NoError(t, b.applyCredit(b.tx).Handle(ctx, command.ApplyCreditCommand{TenantID: b.tid,
		Author: creditapplication.Author{MembershipID: b.actor}, PartyID: b.supplier.String(), SourceKind: creditapplication.SourceDebitNote,
		SourceID: note.ID().String(), Today: tomorrow,
		Lines: []creditapplication.Line{{TargetKind: creditapplication.TargetBill, TargetID: owed.String(), AmountPaise: 3_000}}}))
	live, err := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx).ListLiveBySource(ctx, b.tid, note.ID().String())
	require.NoError(t, err)
	require.Len(t, live, 1)

	source, err := b.reverseCredit(b.tx).Handle(ctx, b.reverseCmd(live[0].ID(), "wrong bill"))
	require.NoError(t, err)

	require.Equal(t, command.SourceRef{Kind: creditapplication.SourceDebitNote, ID: note.ID().String()}, source)
	got, err := notes.GetByID(ctx, b.tid, note.ID())
	require.NoError(t, err)
	require.Equal(t, int64(4_000), got.UnappliedPaise())
	bl, err := adapters.NewBillRepository(purchasePool(t), b.tx).GetByID(ctx, b.tid, owed)
	require.NoError(t, err)
	require.Zero(t, bl.Debited())
	require.Zero(t, bl.Paid())
	require.Equal(t, int64(8_000), bl.Outstanding())
}

// Reversing an opening credit's application to an opening bill through the real adapters: the credit's applied
// amount and the bill's payment are back where they were, persisted (the opening guard lets applied_paise move).
func TestReverseCreditApplication_OpeningCreditPersists(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	credit := b.post(b.supplier, "", "2026-04-01", -12_000)
	owed := b.post(b.supplier, "OLD-1", "2026-05-10", 50_000)
	require.NoError(t, b.applyCredit(b.tx).Handle(ctx, command.ApplyCreditCommand{TenantID: b.tid,
		Author: creditapplication.Author{MembershipID: b.actor}, PartyID: b.supplier.String(), SourceKind: creditapplication.SourceOpening,
		SourceID: credit.String(), Today: creditDay,
		Lines: []creditapplication.Line{{TargetKind: creditapplication.TargetOpening, TargetID: owed.String(), AmountPaise: 5_000}}}))
	live, err := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx).ListLiveBySource(ctx, b.tid, credit.String())
	require.NoError(t, err)
	require.Len(t, live, 1)

	_, err = b.reverseCredit(b.tx).Handle(ctx, b.reverseCmd(live[0].ID(), "wrong bill"))
	require.NoError(t, err)

	src, err := b.openings.GetByID(ctx, b.tid, credit)
	require.NoError(t, err)
	require.Zero(t, src.AppliedPaise())
	require.Equal(t, int64(-12_000), src.OutstandingPaise())
	tgt, err := b.openings.GetByID(ctx, b.tid, owed)
	require.NoError(t, err)
	require.Zero(t, tgt.PaidPaise())
	require.Equal(t, int64(50_000), tgt.OutstandingPaise())
}
