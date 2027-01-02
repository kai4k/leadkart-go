//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — the supplier's money lock (owner 2026-12-15: one write = one aggregate under one lock) on
// real Postgres: two money writes of one supplier queue on it, two suppliers never wait for each other, a write under
// one supplier's lock never waits for another supplier's row, and a money row changed without the lock is refused.

package adapters_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// queuedOnMoneyLock is the statement a writer waits in while another holds its supplier's money lock.
const queuedOnMoneyLock = "%purchase.supplier_money:%"

// paidDay is the day the payments of these tests were made: before the business day, after the bills.
var paidDay = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// underMoneyLock runs fn in one tenant transaction holding sup's money lock, as every money write does.
func (b openingBooks) underMoneyLock(sup supplier.ID, fn func(ctx context.Context) error) error {
	return b.tx.WithinTenantTx(b.t.Context(), tenancy.ID(b.tid), func(ctx context.Context) error {
		if err := adapters.NewSupplierMoneyLock(purchasePool(b.t)).LockMoney(ctx, b.tid, sup.String()); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// toBillLine is a line applying amount to bill id.
func toBillLine(id bill.ID, amount int64) creditapplication.Line {
	return creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: id.String(), AmountPaise: amount}
}

// holdApply runs the apply of payment p to bill x in a transaction held open once its work is done, and answers the
// holder's backend pid, the release and the outcome.
func (b openingBooks) holdApply(p payment.ID, x bill.ID, amount int64) (pid uint32, release chan struct{}, done chan error) {
	b.t.Helper()
	holder := make(chan uint32, 1)
	release, done = make(chan struct{}), make(chan error, 1)
	go func() {
		done <- b.applyCredit(holdingUoW{tx: b.tx, holder: holder, release: release}).Handle(b.t.Context(), b.applyPayment(p, toBillLine(x, amount)))
	}()
	select {
	case pid = <-holder:
	case err := <-done:
		b.t.Fatalf("the first writer ended before holding its locks: %v", err)
	}
	return pid, release, done
}

// Two money writes of one supplier that share no row (two payments, two bills) still queue: the supplier's money is
// one aggregate under one lock. Both commit; neither is a deadlock victim.
func TestMoneyLock_TwoMoneyWritesOfOneSupplierQueue(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	p1, p2 := b.paid(b.supplier, 1, 5_000, paidDay), b.paid(b.supplier, 2, 5_000, paidDay)
	x1, x2 := b.billOwing(1, 8_000), b.billOwing(2, 8_000)

	pid, release, firstDone := b.holdApply(p1, x1, 4_000)
	proceeded, secondDone := make(chan struct{}), make(chan error, 1)
	go func() {
		err := b.applyCredit(b.tx).Handle(ctx, b.applyPayment(p2, toBillLine(x2, 3_000)))
		close(proceeded)
		secondDone <- err
	}()
	queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), queuedOnMoneyLock, pid, proceeded)
	close(release)
	errFirst, errSecond := <-firstDone, <-secondDone

	require.NoError(t, queued, "the second money write of the supplier must queue on its money lock")
	require.NoError(t, errFirst)
	require.NoError(t, errSecond)
	require.Equal(t, int64(4_000), b.owed(x1))
	require.Equal(t, int64(5_000), b.owed(x2))
}

// Money writes of two suppliers never wait for each other: the second commits while the first still holds its lock.
func TestMoneyLock_TwoSuppliersNeverWait(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	other := b
	other.supplier = b.newSupplier()
	p, x := b.paidAdvance(5_000), b.billOwing(1, 8_000)
	q, y := other.paid(other.supplier, 2, 5_000, paidDay), other.billOwing(2, 8_000)

	pid, release, firstDone := b.holdApply(p, x, 4_000)
	proceeded, secondDone := make(chan struct{}), make(chan error, 1)
	go func() {
		err := other.applyCredit(b.tx).Handle(ctx, other.applyPayment(q, toBillLine(y, 3_000)))
		close(proceeded)
		secondDone <- err
	}()
	queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), "%", pid, proceeded)
	errSecond := <-secondDone
	close(release)

	require.ErrorIs(t, queued, pgtest.ErrWriterProceeded, "another supplier's money write must not wait")
	require.NoError(t, errSecond)
	require.NoError(t, <-firstDone)
	require.Equal(t, int64(4_000), b.owed(x))
	require.Equal(t, int64(5_000), other.owed(y))
}

// A write under one supplier's lock never waits for another supplier's row: a target of another supplier is refused
// not_same_party from an unlocked read while that supplier's own writer holds the row. Were it locked first, two
// writers each naming the other's row would wait for each other (40P01).
func TestMoneyLock_ARowOfAnotherSupplierIsNeverWaitedFor(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	other := b
	other.supplier = b.newSupplier()
	p, mine := b.paidAdvance(5_000), b.billOwing(1, 8_000)
	q, theirs := other.paid(other.supplier, 2, 5_000, paidDay), other.billOwing(2, 8_000)

	pid, release, otherDone := other.holdApply(q, theirs, 3_000)
	proceeded, done := make(chan struct{}), make(chan error, 1)
	go func() {
		err := b.applyCredit(b.tx).Handle(ctx, b.applyPayment(p, toBillLine(mine, 1_000), toBillLine(theirs, 1_000)))
		close(proceeded)
		done <- err
	}()
	queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), "%", pid, proceeded)
	err := <-done
	close(release)

	require.ErrorIs(t, queued, pgtest.ErrWriterProceeded, "the write must never wait for the other supplier's bill")
	var le *settlement.LineError
	require.ErrorAs(t, err, &le)
	require.Equal(t, 1, le.Index)
	require.ErrorIs(t, err, creditapplication.ErrNotSameParty)
	require.NoError(t, <-otherDone)
	require.Equal(t, int64(8_000), b.owed(mine), "the refusal wrote nothing")
	require.Equal(t, int64(5_000), other.owed(theirs))
}

// The money lock is transaction-scoped: taken outside a transaction it would end at once, so it is refused.
func TestMoneyLock_OutsideATransactionIsRefused(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	err := adapters.NewSupplierMoneyLock(purchasePool(t)).LockMoney(t.Context(), b.tid, b.supplier.String())
	require.ErrorIs(t, err, adapters.ErrNoTx)
}

// Every change of a supplier's money (a bill's paid, debited or outstanding, a payment's money on account or its
// cancellation, an opening's settlement, a debit note's credit) is refused without the supplier's money lock, and
// writes nothing; under the lock it is written. A change of no money on the same rows (a debit note's credit-note
// reference) needs no lock.
func TestMoneyLock_MoneyChangedWithoutTheLockIsRefused(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	for _, tc := range []struct {
		name string
		// arrange stands the row and answers its money write and a read of its money
		arrange func(b openingBooks) (write func(ctx context.Context) error, money func() int64)
	}{
		{name: "a bill", arrange: func(b openingBooks) (func(ctx context.Context) error, func() int64) {
			x := b.billOwing(1, 8_000)
			return func(ctx context.Context) error {
				return adapters.NewBillRepository(pool, b.tx).UpdateByID(ctx, b.tid, x, func(bl *bill.Bill) (bool, error) {
					return true, bl.ApplyPayment(1_000, creditNow())
				})
			}, func() int64 { return b.owed(x) }
		}},
		{name: "a payment's money on account", arrange: func(b openingBooks) (func(ctx context.Context) error, func() int64) {
			p := b.paidAdvance(5_000)
			return func(ctx context.Context) error {
				return adapters.NewPaymentRepository(pool, b.tx).UpdateByID(ctx, b.tid, p, func(p *payment.Payment) (bool, error) {
					return true, p.UseCredit(1_000, creditNow())
				})
			}, func() int64 { return b.onAccountOf(p) }
		}},
		{name: "a payment's cancellation", arrange: func(b openingBooks) (func(ctx context.Context) error, func() int64) {
			p := b.paidAdvance(5_000)
			return func(ctx context.Context) error {
				return adapters.NewPaymentRepository(pool, b.tx).UpdateByID(ctx, b.tid, p, func(p *payment.Payment) (bool, error) {
					return true, p.Cancel("keyed twice", creditapplication.Author{MembershipID: b.actor}, creditNow())
				})
			}, func() int64 { return b.cancelledCount(p) }
		}},
		{name: "an opening bill", arrange: func(b openingBooks) (func(ctx context.Context) error, func() int64) {
			o := b.post(b.supplier, "OLD-1", "2026-05-10", 8_000)
			return func(ctx context.Context) error {
				return b.openings.UpdateByID(ctx, b.tid, o, func(op *openingpayable.OpeningPayable) (bool, error) {
					return true, op.ApplyPayment(1_000, creditNow())
				})
			}, func() int64 { return b.openingOwed(o) }
		}},
		{name: "a debit note's credit", arrange: func(b openingBooks) (func(ctx context.Context) error, func() int64) {
			note := b.shortNote(1, time.Date(2026, 12, 2, 5, 0, 0, 0, time.UTC))
			return func(ctx context.Context) error {
				return adapters.NewDebitNoteRepository(pool, b.tx).UpdateByID(ctx, b.tid, note.ID(), func(d *debitnote.DebitNote) (bool, error) {
					return true, d.UseCredit(1_000, creditNow())
				})
			}, func() int64 { return b.unappliedOf(note.ID()) }
		}},
	} {
		// arch-test:serial — each case stands its own company
		t.Run(tc.name, func(t *testing.T) {
			b := newOpeningBooks(t)
			write, money := tc.arrange(b)
			before := money()

			err := b.tx.WithinTenantTx(t.Context(), tenancy.ID(b.tid), write)
			require.ErrorIs(t, err, adapters.ErrMoneyLockNotHeld)
			require.Equal(t, before, money(), "the refused write changed nothing")

			other := b.newSupplier()
			require.ErrorIs(t, b.underMoneyLock(other, write), adapters.ErrMoneyLockNotHeld, "another supplier's lock is not this one's")
			require.Equal(t, before, money())

			require.NoError(t, b.underMoneyLock(b.supplier, write))
			require.NotEqual(t, before, money(), "under the supplier's lock the money moved")
		})
	}

	// arch-test:serial — the subtests take their locks one after the other
	t.Run("no money on the row", func(t *testing.T) {
		b := newOpeningBooks(t)
		note := b.shortNote(1, time.Date(2026, 12, 2, 5, 0, 0, 0, time.UTC))
		require.NoError(t, adapters.NewDebitNoteRepository(pool, b.tx).UpdateByID(t.Context(), b.tid, note.ID(), func(d *debitnote.DebitNote) (bool, error) {
			return true, d.RecordCreditNote(debitnote.CreditNote{Ref: "CN-77", Date: creditNow(), AmountPaise: 100,
				Tax: []debitnote.CreditNoteTax{{GSTRateBps: 500, TaxablePaise: 96, CGSTPaise: 2, SGSTPaise: 2}}}, creditNow())
		}), "the credit-note reference is not money")
	})
}

// cancelledCount is 1 when payment p is cancelled, else 0.
func (b openingBooks) cancelledCount(p payment.ID) int64 {
	b.t.Helper()
	got, err := adapters.NewPaymentRepository(purchasePool(b.t), b.tx).GetByID(b.t.Context(), b.tid, p)
	require.NoError(b.t, err)
	if got.CancelledAt() != nil {
		return 1
	}
	return 0
}

// openingOwed is what opening o still owes.
func (b openingBooks) openingOwed(o openingpayable.ID) int64 {
	b.t.Helper()
	got, err := b.openings.GetByID(b.t.Context(), b.tid, o)
	require.NoError(b.t, err)
	return got.OutstandingPaise()
}

// unappliedOf is the credit debit note id has not yet applied.
func (b openingBooks) unappliedOf(id debitnote.ID) int64 {
	b.t.Helper()
	got, err := adapters.NewDebitNoteRepository(purchasePool(b.t), b.tx).GetByID(b.t.Context(), b.tid, id)
	require.NoError(b.t, err)
	return got.UnappliedPaise()
}

// recordPayment is the payment handler over the real adapters.
func (b openingBooks) recordPayment() command.RecordPaymentHandler {
	pool := purchasePool(b.t)
	return command.NewRecordPaymentHandler(b.tx, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx),
		adapters.NewCreditApplicationRepository(pool, b.tx), adapters.NewBillRepository(pool, b.tx), b.openings, adapters.NewSupplierRepository(pool, b.tx),
		adapters.PaymentReader{Reader: b.reader}, adapters.NewDocumentNumberAllocator(pool), time.Now,
		func() payment.ID { return payment.ID(ids.NewV7().String()) }, newApplicationID)
}

// I1 (lane A review): a money write never waits for the supplier's row while it holds the supplier's money lock. A
// supplier edit holds the row FOR NO KEY UPDATE; the inserts of a money write (a payment, its applications) take only
// their foreign key's KEY SHARE on it, which does not conflict. The payment commits while the edit holds the row.
func TestMoneyLock_AMoneyWriteNeverWaitsForASupplierEdit(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	x := b.billOwing(1, 8_000)

	holder, release, editDone := make(chan uint32, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		editDone <- b.tx.WithinTenantTx(ctx, tenancy.ID(b.tid), func(ctx context.Context) error {
			_, err := command.NewChangeSupplierHandler(adapters.NewSupplierRepository(purchasePool(t), b.tx), time.Now).Handle(ctx,
				command.ChangeSupplierCommand{TenantID: b.tid, SupplierID: b.supplier, Change: command.SupplierUpdate,
					Edit: func(supplier.Details) supplier.Details {
						return supplier.Details{Name: "Carton Co renamed " + ids.NewV7().String()[:8], Kind: supplier.KindPacking, StateCode: "29", PaymentTermsDays: 45}
					}})
			if err != nil {
				return err
			}
			tx, ok := pg.TxFromContext(ctx)
			if !ok {
				return errors.New("no transaction on the context")
			}
			holder <- tx.Conn().PgConn().PID()
			select { // a test that dies first cancels ctx, which rolls the edit back
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	var pid uint32
	select {
	case pid = <-holder:
	case err := <-editDone:
		t.Fatalf("the supplier edit ended before holding the supplier's row: %v", err)
	}

	proceeded, done := make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := b.recordPayment().Handle(ctx, command.RecordPaymentCommand{TenantID: b.tid, Actor: b.actor, Author: creditapplication.Author{MembershipID: b.actor},
			SupplierID: b.supplier.String(), AmountPaise: 5_000, Method: payment.MethodNEFT, PaidOn: paidDay, Applications: []creditapplication.Line{toBillLine(x, 3_000)}})
		close(proceeded)
		done <- err
	}()
	queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), "%", pid, proceeded)
	if queued == nil { // the payment waits for the edit: free it, so the test ends
		close(release)
		<-done
		t.Fatal("the payment must not wait for the supplier edit")
	}
	err := <-done
	close(release)

	require.ErrorIs(t, queued, pgtest.ErrWriterProceeded)
	require.NoError(t, err)
	require.NoError(t, <-editDone)
	require.Equal(t, int64(5_000), b.owed(x))
}

// pausingOpenings is an opening payable repository whose writer stops before it locks the opening named pauseAt: it
// hands its backend pid to held (the rows it locked before stay held) and goes on once resume closes.
type pausingOpenings struct {
	openingpayable.Repository
	pauseAt openingpayable.ID
	held    chan<- uint32
	resume  <-chan struct{}
}

func (r pausingOpenings) UpdateByID(ctx context.Context, tid tenancy.ID, id openingpayable.ID, fn func(*openingpayable.OpeningPayable) (bool, error)) error {
	if id == r.pauseAt {
		tx, ok := pg.TxFromContext(ctx)
		if !ok {
			return errors.New("pausingOpenings: no transaction on the context")
		}
		r.held <- tx.Conn().PgConn().PID()
		select { // a test that dies first cancels ctx, which rolls the transaction back
		case <-r.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

// openingBillOn posts an opening bill of b's supplier dated on, owing open, numbered number ("" for one imported
// without its number).
func (b openingBooks) openingBillOn(number string, on time.Time, open int64) openingpayable.ID {
	b.t.Helper()
	o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: b.supplier.String(),
		Kind: openingpayable.KindBill, Number: number, BillDate: on, TermsDays: 30, OpenPaise: open, ImportID: ids.NewV7().String(), Actor: b.actor,
		Now: time.Now().UTC()})
	require.NoError(b.t, err)
	require.NoError(b.t, b.openings.AddMany(b.t.Context(), b.tid, []*openingpayable.OpeningPayable{o}))
	return o.ID()
}

// M2 (lane A review): a number fill that duplicates another opening of the supplier never waits for a money write.
// Writer W applies a payment to O1 (numbered SB-1) and then O2 (numberless, same date), and is held before O2. The
// fill gives O2 the number SB-1. It is refused duplicate from an unlocked read before it takes O2, so it holds
// nothing and waits for nothing; W then settles O2 and commits. Were O2 locked first, the fill's write would wait on
// the unique index for W's rewrite of O1 while W waited for O2: 40P01.
func TestMoneyLock_ADuplicateNumberFillNeverWaitsForAMoneyWrite(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	pool := purchasePool(t)
	on := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	o1, o2 := b.openingBillOn("SB-1", on, 30_000), b.openingBillOn("", on, 30_000)
	p := b.paidAdvance(10_000)

	held, resume, wDone := make(chan uint32, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		w := command.NewApplyCreditHandler(b.tx, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, b.tx), adapters.NewCreditApplicationRepository(pool, b.tx),
			adapters.NewPaymentRepository(pool, b.tx), adapters.NewBillRepository(pool, b.tx),
			pausingOpenings{Repository: b.openings, pauseAt: o2, held: held, resume: resume}, adapters.NewDebitNoteRepository(pool, b.tx),
			time.Now, newApplicationID)
		wDone <- w.Handle(ctx, b.applyPayment(p,
			creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: o1.String(), AmountPaise: 1_000},
			creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: o2.String(), AmountPaise: 1_000}))
	}()
	var holder uint32
	select {
	case holder = <-held:
	case err := <-wDone:
		t.Fatalf("writer W ended before it reached O2: %v", err)
	}

	fEnded, fDone := make(chan struct{}), make(chan error, 1)
	go func() {
		err := command.NewFillOpeningPayableNumberHandler(b.tx, adapters.NewSupplierMoneyLock(pool), b.openings, adapters.NewBillRepository(pool, b.tx), time.Now).Handle(ctx,
			command.FillOpeningPayableNumberCommand{TenantID: b.tid, OpeningPayableID: o2, Number: "SB-1"})
		close(fEnded)
		fDone <- err
	}()
	queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), "%", holder, fEnded)
	close(resume)
	errF, errW := <-fDone, <-wDone

	require.False(t, pg.IsDeadlock(errF), "the fill was aborted as a deadlock victim: %v", errF)
	require.False(t, pg.IsDeadlock(errW), "writer W was aborted as a deadlock victim: %v", errW)
	require.ErrorIs(t, queued, pgtest.ErrWriterProceeded, "the fill must never wait for the money write")
	require.ErrorIs(t, errF, openingpayable.ErrDuplicate)
	require.NoError(t, errW)
	require.Equal(t, int64(29_000), b.openingOwed(o2))
}

// heldChecks counts the statements that ask pg_locks whether the money lock is held (SupplierMoneyLockHeld).
type heldChecks struct{ n atomic.Int32 }

func (c *heldChecks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "SupplierMoneyLockHeld") {
		c.n.Add(1)
	}
	return ctx
}

func (*heldChecks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// M4 (lane A review): the money lock is checked in pg_locks once per transaction and supplier, however many of the
// supplier's money rows the transaction changes; a second supplier is checked once too, and the next transaction
// checks again. The first check is a real read: without the lock the change is still refused.
func TestMoneyLock_IsCheckedOncePerTransactionAndSupplier(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	other := b
	other.supplier = b.newSupplier()
	x1, x2, y := b.billOwing(1, 8_000), b.billOwing(2, 8_000), other.billOwing(3, 8_000)

	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	require.NoError(t, err)
	checks := &heldChecks{}
	cfg.ConnConfig.Tracer = checks
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	txr := pg.NewTransactor(pool)
	locks, bills := adapters.NewSupplierMoneyLock(pool), adapters.NewBillRepository(pool, txr)
	pay := func(ctx context.Context, id bill.ID) error {
		return bills.UpdateByID(ctx, b.tid, id, func(bl *bill.Bill) (bool, error) { return true, bl.ApplyPayment(100, creditNow()) })
	}

	require.ErrorIs(t, txr.WithinTenantTx(t.Context(), tenancy.ID(b.tid), func(ctx context.Context) error { return pay(ctx, x1) }),
		adapters.ErrMoneyLockNotHeld)
	require.EqualValues(t, 1, checks.n.Load(), "refused by a real read")

	require.NoError(t, txr.WithinTenantTx(t.Context(), tenancy.ID(b.tid), func(ctx context.Context) error {
		for _, sup := range []supplier.ID{b.supplier, other.supplier} {
			if err := locks.LockMoney(ctx, b.tid, sup.String()); err != nil {
				return err
			}
		}
		for _, id := range []bill.ID{x1, x2, x1, y} {
			if err := pay(ctx, id); err != nil {
				return err
			}
		}
		return nil
	}))
	require.EqualValues(t, 3, checks.n.Load(), "one read for each of the two suppliers")

	require.NoError(t, txr.WithinTenantTx(t.Context(), tenancy.ID(b.tid), func(ctx context.Context) error {
		if err := locks.LockMoney(ctx, b.tid, b.supplier.String()); err != nil {
			return err
		}
		return pay(ctx, x2)
	}))
	require.EqualValues(t, 4, checks.n.Load(), "a new transaction reads again")
	require.Equal(t, int64(7_800), b.owed(x1), "paid twice")
	require.Equal(t, int64(7_800), b.owed(x2), "paid twice")
	require.Equal(t, int64(7_900), other.owed(y))
}

// N1 (lane A re-review): the memo of a held lock never outlives its transaction. On a pool of one connection the next
// transaction runs on the same connection as the last; whether the last committed or rolled back, a money write
// without the lock is still refused.
func TestMoneyLock_MemoNeverOutlivesItsTransaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  error // what the first transaction returns: nil commits, an error rolls back
	}{
		{name: "after a commit", end: nil},
		{name: "after a rollback", end: errors.New("abandoned")},
	} {
		// arch-test:serial — each case stands its own company
		t.Run(tc.name, func(t *testing.T) {
			b := newOpeningBooks(t)
			x := b.billOwing(1, 8_000)

			cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
			require.NoError(t, err)
			cfg.MaxConns = 1
			pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
			require.NoError(t, err)
			t.Cleanup(pool.Close)
			txr := pg.NewTransactor(pool)
			locks, bills := adapters.NewSupplierMoneyLock(pool), adapters.NewBillRepository(pool, txr)
			pay := func(ctx context.Context) error {
				return bills.UpdateByID(ctx, b.tid, x, func(bl *bill.Bill) (bool, error) { return true, bl.ApplyPayment(100, creditNow()) })
			}

			first := txr.WithinTenantTx(t.Context(), tenancy.ID(b.tid), func(ctx context.Context) error {
				if err := locks.LockMoney(ctx, b.tid, b.supplier.String()); err != nil {
					return err
				}
				if err := pay(ctx); err != nil {
					return err
				}
				return tc.end
			})
			require.Equal(t, tc.end, first)

			err = txr.WithinTenantTx(t.Context(), tenancy.ID(b.tid), pay)
			require.ErrorIs(t, err, adapters.ErrMoneyLockNotHeld, "the next transaction on the same connection does not inherit the lock")
		})
	}
}

// M5 (lane A review): an insert that creates a supplier's money (a payment, a credit application, a debit note) is
// refused without the supplier's money lock, and writes nothing; under the lock it is written.
func TestMoneyLock_MoneyInsertedWithoutTheLockIsRefused(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	for _, tc := range []struct {
		name string
		// arrange answers the insert and a count of what it writes
		arrange func(b openingBooks) (insert func(ctx context.Context) error, count func() int)
	}{
		{name: "a payment", arrange: func(b openingBooks) (func(ctx context.Context) error, func() int) {
			p, err := payment.New(payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
				SupplierID: b.supplier.String(), AmountPaise: 5_000, Method: payment.MethodNEFT, PaidOn: paidDay, Now: creditNow()})
			require.NoError(b.t, err)
			repo := adapters.NewPaymentRepository(pool, b.tx)
			insert := func(ctx context.Context) error { return repo.Add(ctx, p) }
			return insert, func() int { return found(repo.GetByID(b.t.Context(), b.tid, p.ID())) }
		}},
		{name: "a credit application", arrange: func(b openingBooks) (func(ctx context.Context) error, func() int) {
			batch := b.applyFrom(ids.NewV7().String(), creditapplication.TargetBill)
			repo := adapters.NewCreditApplicationRepository(pool, b.tx)
			insert := func(ctx context.Context) error { return repo.Add(ctx, batch) }
			return insert, func() int { return found(repo.GetByID(b.t.Context(), b.tid, batch.Applications()[0].ID())) }
		}},
		{name: "a debit note", arrange: func(b openingBooks) (func(ctx context.Context) error, func() int) {
			d, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
				SupplierID: b.supplier.String(), Reason: debitnote.ReasonShort, Now: creditNow(),
				Lines: []debitnote.LineInput{{Description: "short supply", Qty: 1, RatePaise: 1_000}}})
			require.NoError(b.t, err)
			repo := adapters.NewDebitNoteRepository(pool, b.tx)
			insert := func(ctx context.Context) error { return repo.Add(ctx, d) }
			return insert, func() int { return found(repo.GetByID(b.t.Context(), b.tid, d.ID())) }
		}},
	} {
		// arch-test:serial — each case stands its own company
		t.Run(tc.name, func(t *testing.T) {
			b := newOpeningBooks(t)
			insert, count := tc.arrange(b)

			require.ErrorIs(t, b.tx.WithinTenantTx(t.Context(), tenancy.ID(b.tid), insert), adapters.ErrMoneyLockNotHeld)
			require.Zero(t, count(), "the refused insert wrote nothing")
			require.ErrorIs(t, b.underMoneyLock(b.newSupplier(), insert), adapters.ErrMoneyLockNotHeld, "another supplier's lock is not this one's")
			require.NoError(t, b.underMoneyLock(b.supplier, insert))
			require.Equal(t, 1, count())
		})
	}
}

// found is 1 when a read found its row, else 0.
func found[T any](_ T, err error) int { // arch-test:bare-any-generic — a read's row is only dropped.
	if err != nil {
		return 0
	}
	return 1
}

// pausingNotes is a debit note repository whose writer stops before it locks a note: it hands its backend pid to held
// (the locks it took before stay held) and goes on once resume closes.
type pausingNotes struct {
	debitnote.Repository
	held   chan<- uint32
	resume <-chan struct{}
}

func (r pausingNotes) UpdateByID(ctx context.Context, tid tenancy.ID, id debitnote.ID, fn func(*debitnote.DebitNote) (bool, error)) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return errors.New("pausingNotes: no transaction on the context")
	}
	r.held <- tx.Conn().PgConn().PID()
	select { // a test that dies first cancels ctx, which rolls the transaction back
	case <-r.resume:
	case <-ctx.Done():
		return ctx.Err()
	}
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

// M7 (lane A review): Inventory's no to a goods return (FailDebitNote) and an apply that names that pending note as
// its source, in either order. Both take the supplier's money lock before the note, so the second queues on it and
// neither is a deadlock victim: the failure commits, and the apply finds no credit (source_not_credit). Were the note
// locked before the money lock, the failure would hold the note and wait for the lock while the apply held the lock
// and waited for the note.
func TestMoneyLock_ADebitNoteFailureAndAnApplyOfItQueue(t *testing.T) {
	t.Parallel()
	for _, failFirst := range []bool{true, false} {
		name := "the apply first"
		if failFirst {
			name = "the failure first"
		}
		// arch-test:serial — each case stands its own company
		t.Run(name, func(t *testing.T) {
			b := newOpeningBooks(t)
			ctx := t.Context()
			pool := purchasePool(t)
			notes := adapters.NewDebitNoteRepository(pool, b.tx)
			note, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
				SupplierID: b.supplier.String(), Reason: debitnote.ReasonExpired, Now: creditNow(),
				Lines: []debitnote.LineInput{{ProductID: ids.NewV7().String(), BatchID: ids.NewV7().String(), Qty: 2, RatePaise: 1_000}}})
			require.NoError(t, err)
			require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return notes.Add(ctx, note) }))
			x := b.billOwing(1, 8_000)
			fail := func(uow pg.TenantUnitOfWork, repo debitnote.Repository) error {
				return command.NewFailDebitNoteHandler(uow, adapters.NewSupplierMoneyLock(pool), repo, adapters.NewBillRepository(pool, b.tx), time.Now).
					Handle(ctx, command.FailDebitNoteCommand{TenantID: b.tid, NoteID: note.ID(),
						Failure: debitnote.Failure{Code: debitnote.FailureNotQuarantined, BatchID: note.Lines()[0].BatchID}})
			}
			apply := func(repo debitnote.Repository) error {
				return command.NewApplyCreditHandler(b.tx, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, b.tx),
					adapters.NewCreditApplicationRepository(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx), adapters.NewBillRepository(pool, b.tx),
					b.openings, repo, time.Now, newApplicationID).
					Handle(ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor}, PartyID: b.supplier.String(),
						SourceKind: creditapplication.SourceDebitNote, SourceID: note.ID().String(), Today: creditNow().AddDate(0, 0, 1), Lines: []creditapplication.Line{toBillLine(x, 1_000)}})
			}

			held, release := make(chan uint32, 1), make(chan struct{})
			firstDone, secondDone, proceeded := make(chan error, 1), make(chan error, 1), make(chan struct{})
			go func() {
				if failFirst {
					firstDone <- fail(holdingUoW{tx: b.tx, holder: held, release: release}, notes)
				} else {
					firstDone <- apply(pausingNotes{Repository: notes, held: held, resume: release})
				}
			}()
			var pid uint32
			select {
			case pid = <-held:
			case err := <-firstDone:
				t.Fatalf("the first writer ended before it held the supplier's money lock: %v", err)
			}
			go func() {
				var err error
				if failFirst {
					err = apply(notes)
				} else {
					err = fail(b.tx, notes)
				}
				close(proceeded)
				secondDone <- err
			}()
			queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), queuedOnMoneyLock, pid, proceeded)
			close(release)
			errFirst, errSecond := <-firstDone, <-secondDone
			errFail, errApply := errFirst, errSecond
			if !failFirst {
				errFail, errApply = errSecond, errFirst
			}

			require.False(t, pg.IsDeadlock(errFail), "the failure was aborted as a deadlock victim: %v", errFail)
			require.False(t, pg.IsDeadlock(errApply), "the apply was aborted as a deadlock victim: %v", errApply)
			require.NoError(t, queued, "the second writer must queue on the supplier's money lock")
			require.NoError(t, errFail)
			require.ErrorIs(t, errApply, creditapplication.ErrSourceNotCredit)
			got, err := notes.GetByID(ctx, b.tid, note.ID())
			require.NoError(t, err)
			require.Equal(t, debitnote.StatusFailed, got.Status())
			require.Equal(t, int64(8_000), b.owed(x), "the refused apply wrote nothing")
		})
	}
}
