//go:build integration

// arch-test:no-timeout-needed — per-test clone database; RequireQueued bounds every wait, and each holder is released.
// arch-test:sql-contract — the customer's money lock (P) and the order's row lock (O) on real Postgres: who waits for
// whom, the receivable refresh's lock check, and the invoice's receivable opened by event.

package adapters_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersdb "github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// advisoryWait is the statement a writer queued on a customer's money lock runs.
const advisoryWait = "%pg_advisory_xact_lock%"

// holdingUoW runs a write in a tenant transaction and, once the write has done its work, holds the transaction open
// (its locks held) until release closes: it hands its backend pid to holder first.
type holdingUoW struct {
	tx      *pg.Transactor
	holder  chan<- uint32
	release <-chan struct{}
}

func (u holdingUoW) WithinTx(ctx context.Context, scope pg.TxScope, fn func(ctx context.Context) error) error {
	return u.tx.WithinTx(ctx, scope, func(ctx context.Context) error {
		if err := fn(ctx); err != nil {
			return err
		}
		tx, ok := pg.TxFromContext(ctx)
		if !ok {
			return errors.New("holdingUoW: no transaction on the context")
		}
		u.holder <- tx.Conn().PgConn().PID()
		select { // a test that dies first cancels ctx, which rolls the transaction back
		case <-u.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
}

// moneyBooks is one company of the money-lock tests.
type moneyBooks struct {
	t     *testing.T
	pool  *pgxpool.Pool
	tx    *pg.Transactor
	tid   tenancy.ID
	actor memberid.ID
	ctx   context.Context
	today time.Time
}

func newMoneyBooks(t *testing.T) moneyBooks {
	t.Helper()
	pool := ordersPool(t)
	tid := tenancy.ID(uuid.NewString())
	return moneyBooks{
		t: t, pool: pool, tx: pg.NewTransactor(pool), tid: tid, actor: memberid.ID(uuid.NewString()),
		ctx: tenancy.WithID(t.Context(), tenancy.ID(tid.String())), today: expiry.BusinessDay(time.Now(), 330),
	}
}

func (b moneyBooks) accounts() *adapters.CustomerAccountRepository {
	return adapters.NewCustomerAccountRepository(b.pool, b.tx)
}

// newOrder is an order of the customer, stored, then advanced through the given steps in one write of it (a step may
// store what the order names first: [moneyBooks.tokenPaid] stores its token's receipt).
func (b moneyBooks) newOrder(lead string, steps ...func(*order.Order) error) *order.Order {
	b.t.Helper()
	o, err := order.New(order.NewInput{
		NumberSeq: nextDocSeq(), ID: order.ID(uuid.NewString()), TenantID: b.tid, ApprovedQuotationID: quotation.ID(uuid.NewString()),
		CustomerLeadID: quotation.CustomerLeadID(lead), ConfirmedItems: []quotation.LineItem{sampleLineItem()},
		CreatedByMembershipID: b.actor, Now: nowUTC(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within,
	})
	require.NoError(b.t, err)
	orders := adapters.NewOrderRepository(b.pool, b.tx)
	require.NoError(b.t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error { return orders.Add(ctx, o) }))
	if len(steps) == 0 {
		return o
	}
	require.NoError(b.t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return orders.UpdateByID(ctx, b.tid, o.ID(), func(x *order.Order) (bool, error) {
			for _, step := range steps {
				if err := step(x); err != nil {
					return false, err
				}
			}
			o = x
			return true, nil
		})
	}))
	return o
}

// tokenPaid takes the stored order's token by the receipt that paid it ([storedToken]).
func (b moneyBooks) tokenPaid(o *order.Order) error {
	return o.RecordToken(storedToken(b.t, b.tid, o.ID()), b.actor, nowUTC())
}
func (b moneyBooks) confirmed(o *order.Order) error {
	return o.Confirm(order.ConfirmInput{Actor: b.actor, Now: nowUTC(), ReservationRequestID: uuid.NewString()})
}
func (b moneyBooks) packed(o *order.Order) error { return ordertest.Pack(o, b.actor, nowUTC()) }

// invoiced stores a packed order of the customer and its invoice, the order moved to invoiced, as the issue does
// (no receivable yet), and returns the order and the invoice.
func (b moneyBooks) invoiced(lead string) (*order.Order, *invoice.Invoice) {
	b.t.Helper()
	return b.invoicedAt(lead, nowUTC())
}

// invoicedAt is [moneyBooks.invoiced] with the invoice issued at issuedAt.
func (b moneyBooks) invoicedAt(lead string, issuedAt time.Time) (*order.Order, *invoice.Invoice) {
	b.t.Helper()
	o := b.newOrder(lead, b.tokenPaid, b.confirmed, b.packed)
	return o, b.issue(o, issuedAt, invoice.Issuer{MembershipID: b.actor})
}

// issue stores the invoice of the packed order o, issued at issuedAt by issuer, and moves the order to invoiced, as the
// issue does (no receivable yet).
func (b moneyBooks) issue(o *order.Order, issuedAt time.Time, issuer invoice.Issuer) *invoice.Invoice {
	b.t.Helper()
	var inv *invoice.Invoice
	require.NoError(b.t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		num, err := adapters.NewInvoiceNumberAllocator(b.pool).Allocate(ctx, b.tid, nowUTC(), invoicenumber.KindInvoice)
		if err != nil {
			return err
		}
		if inv, err = invoice.New(invoice.NewInput{
			Seller:    invoice.Seller{GSTIN: "29ABCDE1234F1Z5"},
			TermsDays: 30, DueOn: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
			ID: invoice.ID(uuid.NewString()), TenantID: b.tid, OrderID: o.ID(), Number: num,
			LineItems: o.ConfirmedItems(), TaxBasis: o.TaxBasis(), Totals: o.Totals(),
			Buyer:    invoice.Buyer{LeadID: o.CustomerLeadID().String(), Name: "City Medicos"},
			IssuedAt: issuedAt, Issuer: issuer, TaxRule: gsttax.Sales{},
		}); err != nil {
			return err
		}
		if err := adapters.NewInvoiceRepository(b.pool, b.tx).Add(ctx, inv); err != nil {
			return err
		}
		return adapters.NewOrderRepository(b.pool, b.tx).UpdateByID(ctx, b.tid, o.ID(), func(x *order.Order) (bool, error) {
			return true, x.AttachInvoice(inv.ID().String(), b.actor, nowUTC())
		})
	}))
	return inv
}

// openReceivable runs the invoice's money step, as orders.invoice_issued.v1 does.
func (b moneyBooks) openReceivable(uow pg.UnitOfWork, o *order.Order, inv *invoice.Invoice) error {
	return command.NewOpenInvoiceReceivableHandler(uow, b.accounts(), adapters.NewReceivableStore(b.pool, b.tx), tokenMoney(b.pool, b.tx)).
		Handle(b.ctx, command.OpenInvoiceReceivableCommand{
			TenantID: b.tid, InvoiceID: inv.ID(), OrderID: o.ID(), CustomerLeadID: o.CustomerLeadID().String(),
		})
}

// invoicedAndOpen is [moneyBooks.invoiced] with its receivable open.
func (b moneyBooks) invoicedAndOpen(lead string) (*order.Order, *invoice.Invoice) {
	b.t.Helper()
	o, inv := b.invoiced(lead)
	require.NoError(b.t, b.openReceivable(b.tx, o, inv))
	return o, inv
}

func (b moneyBooks) receivable(inv *invoice.Invoice) (outstanding int64, found bool) {
	b.t.Helper()
	r, err := adapters.NewReceivableStore(b.pool, b.tx).Get(b.ctx, b.tid, inv.ID().String())
	if errors.Is(err, receivable.ErrNotFound) {
		return 0, false
	}
	require.NoError(b.t, err)
	return r.OutstandingPaise, true
}

// view is the invoice's receivable row as the shipped read returns it (a probe of the projection's invoice key), the row the raw
// seeded columns below corrupt and the refresh must put right.
func (b moneyBooks) view(inv *invoice.Invoice) query.ReceivableView {
	b.t.Helper()
	v, err := adapters.NewReceivableStore(b.pool, b.tx).Get(b.ctx, b.tid, inv.ID().String())
	require.NoError(b.t, err)
	return v
}

// openingFigures is the opening's receivable row as the shipped read returns it (a probe of the projection's (kind, document) key).
func (b moneyBooks) openingFigures(id string) query.OpeningFigures {
	b.t.Helper()
	f, err := adapters.NewReceivableStore(b.pool, b.tx).OpeningFigures(b.ctx, b.tid, openingreceivable.ID(id))
	require.NoError(b.t, err)
	return f
}

func (b moneyBooks) newPayID() payment.ID { return payment.ID(uuid.NewString()) }

// chequeSeq numbers the cheques the money-lock tests record (6 digits).
var chequeSeq atomic.Int64

// cheque records a cheque of the customer allocated to the orders (each 1,000 paise), and deposits it when asked.
func (b moneyBooks) cheque(lead string, deposit bool, orders ...*order.Order) cheque.ID {
	b.t.Helper()
	return b.chequeOf(lead, deposit, 1_000, orders...)
}

// chequeOf is [moneyBooks.cheque] with each order allocated each paise.
func (b moneyBooks) chequeOf(lead string, deposit bool, each int64, orders ...*order.Order) cheque.ID {
	b.t.Helper()
	allocs := make([]command.AllocationInput, len(orders))
	for i, o := range orders {
		allocs[i] = command.AllocationInput{OrderID: o.ID().String(), AmountPaise: each}
	}
	cheques := adapters.NewChequeRepository(b.pool, b.tx)
	policy := adapters.NewPolicyReplicaRepository(b.pool, b.tx)
	id, err := command.NewRecordChequeHandler(b.tx, b.accounts(), cheques, adapters.NewOrderRepository(b.pool, b.tx), policy, time.Now,
		func() cheque.ID { return cheque.ID(uuid.NewString()) }).
		Handle(b.ctx, command.RecordChequeCommand{
			TenantID: b.tid, CustomerLeadID: lead, Number: fmt.Sprintf("%06d", chequeSeq.Add(1)%1_000_000), DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos",
			AmountPaise: each * int64(max(len(orders), 1)), ChequeDate: b.today, Allocations: allocs, By: b.actor,
		})
	require.NoError(b.t, err)
	if deposit {
		require.NoError(b.t, command.NewDepositChequeHandler(b.tx, b.accounts(), cheques, adapters.NewDepositSlipRepository(b.pool, b.tx), policy, time.Now).
			Handle(b.ctx, command.ChequeDayCommand{TenantID: b.tid, ChequeID: id}))
	}
	return id
}

func (b moneyBooks) clearCheque(uow pg.UnitOfWork) command.ClearChequeHandler {
	return command.NewClearChequeHandler(uow, b.accounts(), adapters.NewChequeRepository(b.pool, b.tx), adapters.NewPaymentRepository(b.pool, b.tx),
		adapters.NewOutboxEnqueuer(), adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now, b.newPayID)
}

func (b moneyBooks) mintCreditNote(uow pg.UnitOfWork) command.MintCreditNoteHandler {
	return command.NewMintCreditNoteHandler(uow, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), command.MintCreditNoteDeps{Events: adapters.NewOutboxEnqueuer(),
		CreditNotes: adapters.NewCreditNoteRepository(b.pool, b.tx), Invoices: adapters.NewInvoiceRepository(b.pool, b.tx),
		Allocator: adapters.NewInvoiceNumberAllocator(b.pool), Now: time.Now, NewCreditNoteID: func() creditnote.ID { return creditnote.ID(uuid.NewString()) },
	})
}

func (b moneyBooks) creditNoteOn(inv *invoice.Invoice) command.MintCreditNoteCommand {
	return command.MintCreditNoteCommand{
		TenantID: b.tid, InvoiceID: inv.ID(), Kind: invoicenumber.KindCreditNote.String(), Reason: "damaged in transit",
		Lines: []creditnote.LineRequest{{Line: 0, TaxablePaise: 500}}, IssuedByMembership: b.actor,
	}
}

func (b moneyBooks) slips(uow pg.UnitOfWork, bank string) (command.CreateDepositSlipHandler, command.DepositSlipHandler, command.ClearDepositSlipHandler) {
	cheques, slips := adapters.NewChequeRepository(b.pool, b.tx), adapters.NewDepositSlipRepository(b.pool, b.tx)
	policy := adapters.NewPolicyReplicaRepository(b.pool, b.tx)
	return command.NewCreateDepositSlipHandler(uow, b.accounts(), slips, cheques, fixedBank{id: bank}, adapters.NewDocumentNumberAllocator(b.pool), time.Now,
			func() depositslip.ID { return depositslip.ID(uuid.NewString()) }),
		command.NewDepositSlipHandler(uow, b.accounts(), slips, cheques, invoicetest.Parties{}, fixedBank{id: bank}, policy, time.Now),
		command.NewClearDepositSlipHandler(uow, slips, b.clearCheque(uow))
}

// pair runs first under a holdingUoW until it holds its locks, then second, and answers whether second queued behind
// first on the statement queryLike (RequireQueued), then lets first commit; it returns both writers' errors.
func pair(t *testing.T, b moneyBooks, queryLike string, first func(pg.UnitOfWork) error, second func() error) (queued, errFirst, errSecond error) {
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
		err := second()
		close(proceeded)
		secondDone <- err
	}()
	queued = pgtest.RequireQueued(b.ctx, sharedPG.OwnerDSN(t), queryLike, pid, proceeded)
	close(release)
	return queued, <-firstDone, <-secondDone
}

// requireQueuedNoDeadlock is the outcome of a pair that must queue on the money lock and both commit.
func requireQueuedNoDeadlock(t *testing.T, queued, errFirst, errSecond error) {
	t.Helper()
	require.False(t, pg.IsDeadlock(errFirst), "the first writer was a deadlock victim: %v", errFirst)
	require.False(t, pg.IsDeadlock(errSecond), "the second writer was a deadlock victim: %v", errSecond)
	require.NoError(t, queued, "the second writer must queue behind the first on the customer's money lock")
	require.NoError(t, errFirst)
	require.NoError(t, errSecond)
}

// R4: a receivable is written only under its customer's money lock. A refresh run outside it is refused with
// ErrMoneyLockNotHeld and its transaction rolls back (the row is as it was); under it, the same refresh goes through.
func TestMoneyLock_RefreshWithoutTheLockIsRefused(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, inv := b.invoicedAndOpen(lead)
	before, found := b.receivable(inv)
	require.True(t, found)

	p, err := payment.New(payment.NewInput{
		ID: b.newPayID(), TenantID: b.tid, OrderID: o.ID(), Kind: payment.KindRefund, Method: payment.MethodUPI, AmountPaise: 1_000,
		ReceivedAt: nowUTC(), RecordedAt: nowUTC(), RecordedByMembership: b.actor,
	})
	require.NoError(t, err)
	err = b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return adapters.NewPaymentRepository(b.pool, b.tx).Add(ctx, p)
	})
	require.ErrorIs(t, err, adapters.ErrMoneyLockNotHeld, "a payment written without the customer's money lock")
	after, _ := b.receivable(inv)
	require.Equal(t, before, after, "the refused write rolled back")

	refresh := func(lock bool) error {
		return b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
			if lock {
				if err := b.accounts().LockMoney(ctx, b.tid, lead); err != nil {
					return err
				}
			}
			return adapters.RefreshReceivable(ctx, b.tid.String(), o.ID().String())
		})
	}
	require.ErrorIs(t, refresh(false), adapters.ErrMoneyLockNotHeld)
	require.ErrorIs(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		// another customer's lock is not this one's
		if err := b.accounts().LockMoney(ctx, b.tid, uuid.NewString()); err != nil {
			return err
		}
		return adapters.RefreshReceivable(ctx, b.tid.String(), o.ID().String())
	}), adapters.ErrMoneyLockNotHeld)
	require.NoError(t, refresh(true))
}

// tracedMoneyBooks is [newMoneyBooks] on a pool of the test's own whose statements are counted by name.
func tracedMoneyBooks(t *testing.T) (moneyBooks, *pgtest.QueryCounter) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	require.NoError(t, err)
	counter := pgtest.NewQueryCounter()
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	b := newMoneyBooks(t)
	b.pool, b.tx = pool, pg.NewTransactor(pool)
	return b, counter
}

// Task 3 review I2: the refresh's lock check costs no scan of pg_locks (which takes every lock-manager partition lock)
// per order. A lock taken through the MoneyLocker is known to the transaction, so a cheque clearance over two orders
// reads pg_locks never; a lock the transaction took some other way is asked of Postgres once per customer, however
// many of the customer's receivables the transaction refreshes.
func TestMoneyLock_TheCheckReadsPgLocksAtMostOncePerTransactionAndCustomer(t *testing.T) {
	t.Parallel()
	b, counter := tracedMoneyBooks(t)
	lead := uuid.NewString()
	o1, inv1 := b.invoicedAndOpen(lead)
	o2, _ := b.invoicedAndOpen(lead)
	id := b.cheque(lead, true, o1, o2)

	counter.Reset()
	require.NoError(t, b.clearCheque(b.tx).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: id, By: b.actor}))
	require.Positive(t, counter.Counts()["RefreshReceivable"], "the clearance refreshed the receivables")
	require.Zero(t, counter.Counts()["MoneyLockHeld"], "a lock the MoneyLocker took is known without pg_locks")
	got, _ := b.receivable(inv1)
	require.Equal(t, o1.Totals().GrandTotalPaise-tokenPaise-1_000, got, "its held token (applied by the money step) and the cleared line")

	counter.Reset()
	require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		tx, _ := pg.TxFromContext(ctx)
		if err := ordersdb.New(tx).LockCustomerAccount(ctx, ordersdb.LockCustomerAccountParams{TenantID: b.tid.String(), CustomerLeadID: lead}); err != nil {
			return err
		}
		for _, o := range []*order.Order{o1, o2, o1} {
			if err := adapters.RefreshReceivable(ctx, b.tid.String(), o.ID().String()); err != nil {
				return err
			}
		}
		return nil
	}))
	require.Equal(t, 3, counter.Counts()["RefreshReceivable"])
	require.Equal(t, 1, counter.Counts()["MoneyLockHeld"], "a lock taken outside the MoneyLocker: pg_locks once per transaction and customer")
}

// Both refreshes compute what applications moved (applied_in, applied_out) from the applications themselves (plan 2
// Task 5), never from what the row stored: a row whose stored applied columns say more than its applications is put right by
// the next refresh, and still adds up (orders_receivables_adds_up_check). The opening refresh is refused without its
// customer's money lock too.
func TestMoneyLock_RefreshComputesWhatApplicationsMoved(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, inv := b.invoicedAndOpen(lead)
	billed, _ := b.receivable(inv)
	opening := postOpening(t, b, lead, "OB-1", 50_000)

	_, q := replicaOwner(t)
	// a projection that says 3,000 more was set against the invoice than its token's application, and 1,000 of its own
	// credit used, with no application
	require.NoError(t, q.OrdersIZSeedStaleInvoiceApplied(b.ctx, ownerseed.OrdersIZSeedStaleInvoiceAppliedParams{TenantID: b.tid.String(), InvoiceID: inv.ID().String()}))
	require.NoError(t, q.OrdersIZSeedOpeningApplied(b.ctx, ownerseed.OrdersIZSeedOpeningAppliedParams{Applied: 2000, TenantID: b.tid.String(), OpeningReceivableID: opening}))

	require.ErrorIs(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return adapters.RefreshOpeningReceivables(ctx, b.tid.String(), opening)
	}), adapters.ErrMoneyLockNotHeld)
	require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := b.accounts().LockMoney(ctx, b.tid, lead); err != nil {
			return err
		}
		if err := adapters.RefreshReceivable(ctx, b.tid.String(), o.ID().String()); err != nil {
			return err
		}
		return adapters.RefreshOpeningReceivables(ctx, b.tid.String(), opening)
	}))

	got, _ := b.receivable(inv)
	require.Equal(t, billed, got, "the invoice owes what its applications (its held token's) leave")
	view := b.view(inv)
	require.Equal(t, tokenPaise, view.AppliedInPaise, "the token the invoice's money step applied")
	require.Zero(t, view.AppliedOutPaise)
	fig := b.openingFigures(opening)
	require.Zero(t, fig.AppliedInPaise)
	require.Equal(t, int64(50_000), fig.OutstandingPaise, "the opening owes its open amount")
}

// R1-R3: a confirm takes its order's row lock (O) and then the customer's money lock (P); a refund of the same
// customer is a money write, P only, and its payment's foreign key takes KEY SHARE on the order, which the confirm's
// FOR NO KEY UPDATE never blocks. Whichever goes first, the other queues on P and both commit: 40P01 never. (Before
// Task 3 the refund locked the order: confirm holding O and waiting P, refund holding P and waiting O, a deadlock.)
func TestMoneyLock_ConfirmAndRefundOfOneCustomerNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, refundFirst := range []bool{true, false} {
		name := map[bool]string{true: "the refund holds P", false: "the confirm holds O and P"}[refundFirst]
		// arch-test:serial — the two orders of one pair, one after the other: each holds a lock while RequireQueued watches it
		t.Run(name, func(t *testing.T) {
			b := newMoneyBooks(t)
			storeCreditPolicy(t, b.tx, b.tid, 100_000_000)
			lead := uuid.NewString()
			o := b.newOrder(lead, b.tokenPaid)
			confirm := func(uow pg.UnitOfWork) error {
				_, err := command.NewConfirmOrderHandler(uow, adapters.NewOrderRepository(b.pool, b.tx), adapters.NewQuotationRepository(b.pool, b.tx),
					adapters.NewPaymentRepository(b.pool, b.tx), b.receipts(), adapters.NewOrderMoney(b.pool, b.tx), adapters.NewOutboxEnqueuer(), b.accounts(), b.accounts(), adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now, uuid.NewString).
					Handle(b.ctx, command.ConfirmOrderCommand{TenantID: b.tid, OrderID: o.ID(), ConfirmedByMembership: b.actor})
				return err
			}
			pay := func(uow pg.UnitOfWork, kind payment.Kind) error {
				_, err := command.NewRecordPaymentHandler(uow, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), adapters.NewPaymentRepository(b.pool, b.tx),
					adapters.NewOrderMoney(b.pool, b.tx), time.Now, adapters.NewPolicyReplicaRepository(b.pool, b.tx), b.newPayID).
					Handle(b.ctx, command.RecordPaymentCommand{TenantID: b.tid, OrderID: o.ID(), Kind: string(kind), Method: string(payment.MethodUPI),
						AmountPaise: 500, RecordedByMembership: b.actor})
				return err
			}
			addPayment(t, adapters.NewPaymentRepository(b.pool, b.tx), b.tid, o.ID().String(), payment.KindFull, 500, nowUTC()) // money paid on the order (a cleared cheque), so a refund of it is within its cap (T10)
			refund := func(uow pg.UnitOfWork) error { return pay(uow, payment.KindRefund) }
			var queued, e1, e2 error
			if refundFirst {
				queued, e1, e2 = pair(t, b, advisoryWait, refund, func() error { return confirm(b.tx) })
			} else {
				queued, e1, e2 = pair(t, b, advisoryWait, confirm, func() error { return refund(b.tx) })
			}
			requireQueuedNoDeadlock(t, queued, e1, e2)
			got, err := adapters.NewOrderRepository(b.pool, b.tx).GetByID(b.ctx, b.tid, o.ID())
			require.NoError(t, err)
			require.Equal(t, order.StateConfirmed, got.State())
			paid, err := adapters.NewPaymentRepository(b.pool, b.tx).ListByOrder(b.ctx, b.tid, o.ID())
			require.NoError(t, err)
			require.Len(t, paid, 2, "the money paid and its refund")
			require.Equal(t, payment.KindRefund, paid[1].Kind())
		})
	}
}

// R1/R3 (plan 2 T7): a confirm (O, then P for its credit gate) and a token receipt (P, its insert naming the order
// through the foreign key, which takes KEY SHARE on the order's row) of one customer queue on P and both commit,
// whichever holds first; 40P01 never.
//
//   - The receipt holds P and the KEY SHARE on order A it names; the order moves on (another transaction takes A for NO
//     KEY UPDATE, as every order writer does, and takes an earlier receipt as its token), then the confirm takes A's row lock without waiting
//     for the KEY SHARE and queues on P.
//   - The confirm holds O (order A) and P; a token receipt for the customer's order B (a receipt for A is refused
//     before any lock: A is past its token) queues on P.
func TestMoneyLock_ConfirmAndTokenReceiptOfOneCustomerNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, receiptFirst := range []bool{true, false} {
		name := map[bool]string{true: "the token receipt holds P", false: "the confirm holds O and P"}[receiptFirst]
		// arch-test:serial — the two writers of one pair, one after the other: each holds a lock while RequireQueued watches it
		t.Run(name, func(t *testing.T) {
			b := newMoneyBooks(t)
			storeCreditPolicy(t, b.tx, b.tid, 100_000_000)
			lead := uuid.NewString()
			orders := adapters.NewOrderRepository(b.pool, b.tx)
			a := b.newOrder(lead)
			tokenFor := a
			if !receiptFirst {
				require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
					return orders.UpdateByID(ctx, b.tid, a.ID(), func(o *order.Order) (bool, error) { return true, b.tokenPaid(o) })
				}))
				tokenFor = b.newOrder(lead)
			}
			confirm := func(uow pg.UnitOfWork) error {
				_, err := command.NewConfirmOrderHandler(uow, orders, adapters.NewQuotationRepository(b.pool, b.tx), adapters.NewPaymentRepository(b.pool, b.tx),
					b.receipts(), adapters.NewOrderMoney(b.pool, b.tx), adapters.NewOutboxEnqueuer(), b.accounts(), b.accounts(), adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now, uuid.NewString).
					Handle(b.ctx, command.ConfirmOrderCommand{TenantID: b.tid, OrderID: a.ID(), ConfirmedByMembership: b.actor})
				return err
			}
			var recorded receipt.ID
			record := func(uow pg.UnitOfWork) error {
				res, err := b.recordReceiptOn(uow).Handle(b.ctx, command.RecordReceiptCommand{TenantID: b.tid, By: b.actor, CustomerLeadID: lead,
					AmountPaise: 5_000, Method: string(payment.MethodUPI), OrderID: tokenFor.ID().String()})
				recorded = res.ReceiptID
				return err
			}
			var queued, e1, e2 error
			if receiptFirst {
				earlier := b.tokenReceipt(a, 5_000) // a receipt for A recorded before, pending until the order answers it
				accept := command.NewAcceptTokenReceiptHandler(b.tx, orders, b.receipts(), adapters.NewTokenAnswerRepository(b.pool, b.tx),
					adapters.NewOutboxEnqueuer(), time.Now)
				queued, e1, e2 = pair(t, b, advisoryWait, record, func() error {
					// the order moves on under the receipt's KEY SHARE: it takes the earlier receipt as its token under its row lock
					// only (O, FOR NO KEY UPDATE), which never waits for the KEY SHARE
					if err := accept.Handle(b.ctx, command.AcceptTokenReceiptCommand{TenantID: b.tid, OrderID: a.ID(), ReceiptID: earlier, By: b.actor}); err != nil {
						return err
					}
					return confirm(b.tx)
				})
			} else {
				queued, e1, e2 = pair(t, b, advisoryWait, confirm, func() error { return record(b.tx) })
			}
			requireQueuedNoDeadlock(t, queued, e1, e2)
			got, err := orders.GetByID(b.ctx, b.tid, a.ID())
			require.NoError(t, err)
			require.Equal(t, order.StateConfirmed, got.State())
			ids, err := b.receipts().ListEarmarkedByOrder(b.ctx, b.tid, tokenFor.ID().String())
			require.NoError(t, err)
			require.Contains(t, ids, recorded, "the token receipt is earmarked to its order")
			r, err := b.receipts().GetByID(b.ctx, b.tid, recorded)
			require.NoError(t, err)
			require.Equal(t, receipt.EarmarkPending, r.Earmark(), "the token receipt is saved pending")
		})
	}
}

// R2/R3: a cheque cleared over two orders A and B of one customer and a credit note on B's invoice queue on the
// customer's money lock, whichever goes first, and both commit (before Task 3 each held one order and waited for the
// other's: 40P01).
func TestMoneyLock_ChequeClearanceOverTwoOrdersAndACreditNoteQueue(t *testing.T) {
	t.Parallel()
	for _, clearFirst := range []bool{true, false} {
		name := map[bool]string{true: "the clearance holds P", false: "the credit note holds P"}[clearFirst]
		// arch-test:serial — the two orders of one pair, one after the other: each holds a lock while RequireQueued watches it
		t.Run(name, func(t *testing.T) {
			b := newMoneyBooks(t)
			lead := uuid.NewString()
			a, _ := b.invoicedAndOpen(lead)
			bo, binv := b.invoicedAndOpen(lead)
			id := b.cheque(lead, true, a, bo)
			clear := func(uow pg.UnitOfWork) error {
				return b.clearCheque(uow).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: id, By: b.actor})
			}
			note := func(uow pg.UnitOfWork) error {
				_, err := b.mintCreditNote(uow).Handle(b.ctx, b.creditNoteOn(binv))
				return err
			}
			before, _ := b.receivable(binv)
			var queued, e1, e2 error
			if clearFirst {
				queued, e1, e2 = pair(t, b, advisoryWait, clear, func() error { return note(b.tx) })
			} else {
				queued, e1, e2 = pair(t, b, advisoryWait, note, func() error { return clear(b.tx) })
			}
			requireQueuedNoDeadlock(t, queued, e1, e2)
			notes, err := adapters.NewCreditNoteRepository(b.pool, b.tx).ListByInvoice(b.ctx, b.tid, binv.ID())
			require.NoError(t, err)
			require.Len(t, notes, 1)
			after, _ := b.receivable(binv)
			require.Equal(t, before-1_000-notes[0].AmountPaise(), after, "B's invoice counts the cleared line and the credit note")
		})
	}
}

// Task 2 review Minor 1: a cheque write locks no order. With an order row held by another transaction (FOR NO KEY
// UPDATE, as every order writer takes it), the clearance of a cheque that pays that order does not wait for it.
func TestMoneyLock_ChequeClearanceDoesNotWaitForAHeldOrder(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, inv := b.invoicedAndOpen(lead)
	id := b.cheque(lead, true, o)

	queued, errHold, errClear := pair(t, b, "%", func(uow pg.UnitOfWork) error {
		return uow.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
			return adapters.NewOrderRepository(b.pool, b.tx).UpdateByID(ctx, b.tid, o.ID(), func(*order.Order) (bool, error) { return false, nil })
		})
	}, func() error {
		return b.clearCheque(b.tx).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: id, By: b.actor})
	})
	require.ErrorIs(t, queued, pgtest.ErrWriterProceeded, "the clearance must never queue on the order's row lock")
	require.NoError(t, errHold)
	require.NoError(t, errClear)
	got, _ := b.receivable(inv)
	require.Equal(t, o.Totals().GrandTotalPaise-tokenPaise-1_000, got, "its held token (applied by the money step) and the cleared line")
}

// R2: two deposit slips, each with a cheque of customer X and one of Y, cleared at once: each takes both customers'
// money locks in ascending lead id before any cheque, so whichever goes first the other queues and both commit. Run
// both ways (slip 1 holds first, then slip 2), as every pair of the lock rules is.
func TestMoneyLock_TwoDepositSlipsOverTwoCustomersNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, s1First := range []bool{true, false} {
		name := map[bool]string{true: "slip 1 holds P", false: "slip 2 holds P"}[s1First]
		// arch-test:serial — the two orders of one pair, one after the other: each holds a lock while RequireQueued watches it
		t.Run(name, func(t *testing.T) {
			b := newMoneyBooks(t)
			x, y := uuid.NewString(), uuid.NewString()
			ox, _ := b.invoicedAndOpen(x)
			oy, _ := b.invoicedAndOpen(y)
			bank := uuid.NewString()
			create, deposit, _ := b.slips(b.tx, bank)
			slip := func(ids ...cheque.ID) depositslip.ID {
				in := make([]string, len(ids))
				for i, id := range ids {
					in[i] = id.String()
				}
				s, err := create.Handle(b.ctx, command.CreateDepositSlipCommand{TenantID: b.tid, BankAccountID: bank, ChequeIDs: in, By: b.actor})
				require.NoError(t, err)
				require.NoError(t, deposit.Handle(b.ctx, command.DepositSlipCommand{TenantID: b.tid, SlipID: s}))
				return s
			}
			s1 := slip(b.cheque(x, false, ox), b.cheque(y, false, oy))
			s2 := slip(b.cheque(y, false, oy), b.cheque(x, false, ox))
			first, second := s1, s2
			if !s1First {
				first, second = s2, s1
			}
			clear := func(uow pg.UnitOfWork, s depositslip.ID) error {
				_, _, c := b.slips(uow, bank)
				return c.Handle(b.ctx, command.ClearDepositSlipCommand{TenantID: b.tid, SlipID: s, By: b.actor})
			}
			queued, e1, e2 := pair(t, b, advisoryWait, func(uow pg.UnitOfWork) error { return clear(uow, first) }, func() error { return clear(b.tx, second) })
			requireQueuedNoDeadlock(t, queued, e1, e2)
			for _, o := range []*order.Order{ox, oy} {
				paid, err := adapters.NewPaymentRepository(b.pool, b.tx).ListByOrder(b.ctx, b.tid, o.ID())
				require.NoError(t, err)
				require.Len(t, paid, 2, "each order is paid by both slips")
			}
		})
	}
}

// R2 (F16): a deposit slip made over X's and Y's in-hand cheques takes both customers' money locks (read unlocked by
// ListByIDs) before it locks any cheque, so it and the clearance of another of Y's cheques queue on Y's lock, whichever
// goes first, and both commit.
func TestMoneyLock_DepositSlipCreateAndChequeClearanceQueue(t *testing.T) {
	t.Parallel()
	for _, createFirst := range []bool{true, false} {
		name := map[bool]string{true: "the slip holds P", false: "the clearance holds P"}[createFirst]
		// arch-test:serial — the two orders of one pair, one after the other: each holds a lock while RequireQueued watches it
		t.Run(name, func(t *testing.T) {
			b := newMoneyBooks(t)
			x, y := uuid.NewString(), uuid.NewString()
			ox, _ := b.invoicedAndOpen(x)
			oy, _ := b.invoicedAndOpen(y)
			onSlip := []string{b.cheque(x, false, ox).String(), b.cheque(y, false, oy).String()}
			deposited := b.cheque(y, true, oy)
			bank := uuid.NewString()
			create := func(uow pg.UnitOfWork) error {
				c, _, _ := b.slips(uow, bank)
				_, err := c.Handle(b.ctx, command.CreateDepositSlipCommand{TenantID: b.tid, BankAccountID: bank, ChequeIDs: onSlip, By: b.actor})
				return err
			}
			clear := func(uow pg.UnitOfWork) error {
				return b.clearCheque(uow).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: deposited, By: b.actor})
			}
			var queued, e1, e2 error
			if createFirst {
				queued, e1, e2 = pair(t, b, advisoryWait, create, func() error { return clear(b.tx) })
			} else {
				queued, e1, e2 = pair(t, b, advisoryWait, clear, func() error { return create(b.tx) })
			}
			requireQueuedNoDeadlock(t, queued, e1, e2)
		})
	}
}

// invoiceGuards are an issue's guards that pass: fresh stock with an MRP, registered parties, 30-day terms.
type invoiceGuards struct{}

func (invoiceGuards) HoldsUnsellableStock(context.Context, tenancy.ID, order.ID) (bool, error) {
	return false, nil
}
func (invoiceGuards) HeldBatchMissingForInvoice(context.Context, tenancy.ID, order.ID) (command.HeldBatch, bool, error) {
	return command.HeldBatch{}, false, nil
}
func (invoiceGuards) InvoiceTerms(context.Context, tenancy.ID) (int, int, error) { return 30, 330, nil }

// The invoice's issue is an order transaction: it takes the order's lock and the invoice number, never the customer's
// money lock, so it commits while another transaction holds that lock; the receivable is not there until the money
// step (orders.invoice_issued.v1) runs, after which it owes the invoice's total less the held token it applies.
func TestMoneyLock_InvoiceIssueTakesNoMoneyLock(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead, b.tokenPaid, b.confirmed, b.packed)
	issue := command.NewInvoiceOrderHandler(b.tx, adapters.NewOrderRepository(b.pool, b.tx), adapters.NewInvoiceRepository(b.pool, b.tx),
		adapters.NewInvoiceNumberAllocator(b.pool), command.InvoiceOrderDeps{
			Stock: invoiceGuards{}, HeldGaps: invoiceGuards{}, Parties: quotationtest.SupplyStates{}, Terms: invoiceGuards{}, Events: adapters.NewOutboxEnqueuer(),
			Blocks: invoicetest.Parties{}, Batches: invoicetest.Batches{Orders: adapters.NewOrderRepository(b.pool, b.tx)},
		}, time.Now, func() invoice.ID { return invoice.ID(uuid.NewString()) })

	var res command.InvoiceOrderResult
	queued, errHold, errIssue := pair(t, b, "%", func(uow pg.UnitOfWork) error {
		return uow.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error { return b.accounts().LockMoney(ctx, b.tid, lead) })
	}, func() error {
		var err error
		res, err = issue.Handle(b.ctx, command.InvoiceOrderCommand{
			TenantID: b.tid, OrderID: o.ID(), IssuedByMembership: b.actor, Author: invoice.Issuer{MembershipID: b.actor},
		})
		return err
	})
	require.ErrorIs(t, queued, pgtest.ErrWriterProceeded, "the issue must never wait for the customer's money lock")
	require.NoError(t, errHold)
	require.NoError(t, errIssue)

	inv, err := adapters.NewInvoiceRepository(b.pool, b.tx).GetByID(b.ctx, b.tid, res.InvoiceID)
	require.NoError(t, err)
	_, found := b.receivable(inv)
	require.False(t, found, "the receivable opens by the event, not in the issue")
	evts := ordersOutboxOf[integrationevents.InvoiceIssuedV1](t, b.tid)
	require.Len(t, evts, 1)
	require.Equal(t, lead, evts[0].CustomerLeadID)

	require.NoError(t, b.openReceivable(b.tx, o, inv))
	owed, found := b.receivable(inv)
	require.True(t, found)
	require.Equal(t, inv.GrandTotalPaise()-tokenPaise, owed, "the total less the held token the money step applied")
}

// An operator issues inside the company's operator scope (review C1): the invoice, every sales-ledger line and, after
// the money step, the receivable store the operator's person and no membership.
func TestInvoiceIssue_ByAnOperatorStoresThePersonOnEveryRow(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead, b.tokenPaid, b.confirmed, b.packed)
	operator := uuid.NewString()
	issue := command.NewInvoiceOrderHandler(b.tx, adapters.NewOrderRepository(b.pool, b.tx), adapters.NewInvoiceRepository(b.pool, b.tx),
		adapters.NewInvoiceNumberAllocator(b.pool), command.InvoiceOrderDeps{
			Stock: invoiceGuards{}, HeldGaps: invoiceGuards{}, Parties: quotationtest.SupplyStates{}, Terms: invoiceGuards{}, Events: adapters.NewOutboxEnqueuer(),
			Blocks: invoicetest.Parties{}, Batches: invoicetest.Batches{Orders: adapters.NewOrderRepository(b.pool, b.tx)},
		}, time.Now, func() invoice.ID { return invoice.ID(uuid.NewString()) })
	res, err := issue.Handle(b.ctx, command.InvoiceOrderCommand{
		TenantID: b.tid, OrderID: o.ID(), IssuedByMembership: b.actor, Author: invoice.Issuer{OperatorPersonID: operator},
	})
	require.NoError(t, err)
	inv, err := adapters.NewInvoiceRepository(b.pool, b.tx).GetByID(b.ctx, b.tid, res.InvoiceID)
	require.NoError(t, err)
	require.NoError(t, b.openReceivable(b.tx, o, inv))

	_, q := replicaOwner(t)
	type author struct {
		Membership *string
		Person     *string
	}
	pair := func(membership, person string) author { return author{authorOrNil(membership), authorOrNil(person)} }
	p := ownerseed.OrdersIZReadInvoiceAuthorsParams{TenantID: b.tid.String(), InvoiceID: inv.ID().String()}
	want := author{Person: &operator}
	invoiceRows, err := q.OrdersIZReadInvoiceAuthors(b.ctx, p)
	require.NoError(t, err)
	require.Len(t, invoiceRows, 1, "the invoice")
	require.Equal(t, want, pair(invoiceRows[0].Membership, invoiceRows[0].Person), "the invoice")
	ledgerRows, err := q.OrdersIZReadLedgerAuthors(b.ctx, ownerseed.OrdersIZReadLedgerAuthorsParams(p))
	require.NoError(t, err)
	ledger := make([]author, 0, len(ledgerRows))
	for _, r := range ledgerRows {
		ledger = append(ledger, pair(r.Membership, r.Person))
	}
	require.Len(t, ledger, len(inv.LineItems()), "one ledger row per invoice line")
	for _, a := range ledger {
		require.Equal(t, want, a, "a sales-ledger line")
	}
	receivableRows, err := q.OrdersIZReadReceivableAuthors(b.ctx, ownerseed.OrdersIZReadReceivableAuthorsParams(p))
	require.NoError(t, err)
	require.Len(t, receivableRows, 1, "the receivable")
	require.Equal(t, want, pair(receivableRows[0].Membership, receivableRows[0].Person), "the receivable")
}

// The money step is idempotent: handled twice (a redelivery), it leaves one receivable owing the invoice's total less the
// held token, applied once.
func TestOpenInvoiceReceivable_CreatesTheRowOnce(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o, inv := b.invoiced(uuid.NewString())
	require.NoError(t, b.openReceivable(b.tx, o, inv))
	require.NoError(t, b.openReceivable(b.tx, o, inv))
	owed, found := b.receivable(inv)
	require.True(t, found)
	require.Equal(t, inv.GrandTotalPaise()-tokenPaise, owed, "the total less the held token the money step applied")
	var rows, applied int64
	require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) (err error) {
		tx, _ := pg.TxFromContext(ctx)
		q := ownerseed.New(tx)
		if rows, err = q.OrdersIZCountReceivablesOfOrder(ctx, ownerseed.OrdersIZCountReceivablesOfOrderParams{TenantID: b.tid.String(), OrderID: o.ID().String()}); err != nil {
			return err
		}
		applied, err = q.OrdersIZCountInvoiceApplications(ctx, ownerseed.OrdersIZCountInvoiceApplicationsParams{TenantID: b.tid.String(), InvoiceID: inv.ID().String()})
		return err
	}))
	require.EqualValues(t, 1, rows)
	require.EqualValues(t, 1, applied, "the held token is applied once")
}

// F4: between the issue and its money step the invoiced order is still counted, once, as unbilled; after the step it
// is counted once, as owed.
func TestCustomerExposure_CountsAnInvoiceAwaitingItsReceivable(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, inv := b.invoiced(lead)
	ex, err := b.accounts().Exposure(b.ctx, b.tid, lead, nowUTC())
	require.NoError(t, err)
	require.Equal(t, o.Totals().GrandTotalPaise-tokenPaise, ex.UnbilledPaise, "an invoice awaiting its receivable is unbilled, net of its held token")
	require.Zero(t, ex.ReceivablePaise)
	require.Zero(t, ex.CreditToApplyPaise, "the held token is the order's money, never the customer's credit to apply")

	require.NoError(t, b.openReceivable(b.tx, o, inv))
	ex, err = b.accounts().Exposure(b.ctx, b.tid, lead, nowUTC())
	require.NoError(t, err)
	require.Zero(t, ex.UnbilledPaise, "once open, the invoice is no longer unbilled")
	require.Equal(t, inv.GrandTotalPaise()-tokenPaise, ex.ReceivablePaise, "owed less the held token the money step applied")
}

// An invoiced order whose receivable has not opened yet is counted once as unbilled in every later state (delivered and
// complete too: its orders.invoice_issued.v1 may have dead-lettered), and once as owed after the money step.
func TestCustomerExposure_CountsAnInvoiceAwaitingItsReceivableThroughDispatch(t *testing.T) {
	t.Parallel()
	for _, state := range []order.State{order.StateDispatching, order.StateDispatched, order.StateDelivered, order.StateComplete} {
		// arch-test:serial — one company per state, each its own rows
		t.Run(string(state), func(t *testing.T) {
			b := newMoneyBooks(t)
			lead := uuid.NewString()
			o, inv := b.invoiced(lead)
			require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
				return adapters.NewOrderRepository(b.pool, b.tx).UpdateByID(ctx, b.tid, o.ID(), func(x *order.Order) (bool, error) {
					if err := x.StartDispatch(b.actor, nowUTC()); err != nil {
						return false, err
					}
					if state == order.StateDispatching {
						return true, nil
					}
					if err := x.ConfirmDispatch(uuid.NewString(), b.actor, nowUTC()); err != nil || state == order.StateDispatched {
						return true, err
					}
					if err := x.MarkDelivered(b.actor, nowUTC()); err != nil || state == order.StateDelivered {
						return true, err
					}
					return true, x.MarkComplete(b.actor, nowUTC())
				})
			}))
			ex, err := b.accounts().Exposure(b.ctx, b.tid, lead, nowUTC())
			require.NoError(t, err)
			require.Equal(t, o.Totals().GrandTotalPaise-tokenPaise, ex.UnbilledPaise, "an invoice awaiting its receivable is unbilled, net of its held token")
			require.Zero(t, ex.ReceivablePaise)

			require.NoError(t, b.openReceivable(b.tx, o, inv))
			ex, err = b.accounts().Exposure(b.ctx, b.tid, lead, nowUTC())
			require.NoError(t, err)
			require.Zero(t, ex.UnbilledPaise, "once open, the invoice is no longer unbilled")
			require.Equal(t, inv.GrandTotalPaise()-tokenPaise, ex.ReceivablePaise, "owed less the held token the money step applied")
		})
	}
}

// postOpening posts one opening bill of the customer owing open paise, and returns its id.
func postOpening(t *testing.T, b moneyBooks, lead, number string, open int64) string {
	t.Helper()
	o, err := openingreceivable.New(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: b.tid, CustomerLeadID: lead, Kind: openingreceivable.KindBill,
		Number: number, BillDate: date(t, "2026-04-10"), TermsDays: 30, OpenPaise: open, ImportID: uuid.NewString(),
		Actor: b.actor, Now: nowUTC(),
	})
	require.NoError(t, err)
	require.NoError(t, adapters.NewOpeningReceivableRepository(b.pool, b.tx).AddMany(b.ctx, b.tid, []*openingreceivable.OpeningReceivable{o}))
	return o.ID().String()
}

// ordersOutboxOf drains the outbox and answers the company's events of type E.
func ordersOutboxOf[E interface {
	integrationevents.Event
	TenantID() uuid.UUID
}](t *testing.T, tid tenancy.ID) []E {
	t.Helper()
	var zero E
	var out []E
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, ordersPool(t)) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != zero.Topic() {
			continue
		}
		var e E
		require.NoError(t, json.Unmarshal(row.Message.Payload, &e))
		if e.TenantID().String() == tid.String() {
			out = append(out, e)
		}
	}
	return out
}

// A bill's number filled later is no money write (no money lock): the fill writes the number on the opening and on its
// receivable, and nothing else, so what applications moved onto the bill stays as stored.
func TestFillOpeningNumber_ChangesOnlyTheNumber(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	id := postOpening(t, b, lead, "", 30_000)
	_, q := replicaOwner(t)
	require.NoError(t, q.OrdersIZSeedOpeningApplied(b.ctx, ownerseed.OrdersIZSeedOpeningAppliedParams{Applied: 4000, TenantID: b.tid.String(), OpeningReceivableID: id}))

	require.NoError(t, adapters.NewOpeningReceivableRepository(b.pool, b.tx).UpdateByID(b.ctx, b.tid, openingreceivable.ID(id),
		func(o *openingreceivable.OpeningReceivable) (bool, error) { return o.FillNumber("OB-77") }))

	row, err := q.OrdersIZReadOpeningReceivableRow(b.ctx, ownerseed.OrdersIZReadOpeningReceivableRowParams{TenantID: b.tid.String(), OpeningReceivableID: id})
	require.NoError(t, err)
	number, applied, outstanding := row.InvoiceNumber, row.AppliedInPaise, row.OutstandingPaise
	require.Equal(t, "OB-77", number)
	require.Equal(t, int64(4_000), applied, "applied_in kept")
	require.Equal(t, int64(26_000), outstanding, "the outstanding is not recomputed")
}

// underOrderMoneyLock runs fn in a tenant transaction holding the money lock of the order's customer, as every money
// writer does (a test that writes a payment, a write-off or a credit note straight through its repository).
func underOrderMoneyLock(t *testing.T, tx *pg.Transactor, tid tenancy.ID, orderID string, fn func(ctx context.Context) error) error {
	t.Helper()
	pool := ordersPool(t)
	return tx.WithinTx(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), pg.TxScopeTenant, func(ctx context.Context) error {
		o, err := adapters.NewOrderRepository(pool, tx).GetByID(ctx, tid, order.ID(orderID))
		if err != nil {
			return err
		}
		if err := adapters.NewCustomerAccountRepository(pool, tx).LockMoney(ctx, tid, o.CustomerLeadID().String()); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// Task 3 review, optional hardening (ruled in): a cheque, a deposit slip and an approval request are locked FOR NO KEY
// UPDATE, as an order is. No writer of those rows changes a key a foreign key can use (their updates write the state,
// dates and decision columns; the unique indexes on them are partial, which a foreign key never uses), so a foreign-key
// insert naming a locked row (a payment, allocation or return of a cheque, a slip's cheque line, a write-off of its
// request), which takes FOR KEY SHARE, never waits for the writer: the self-wait of a second connection is impossible
// by construction. Two writers of the same row still queue.
func TestMoneyLock_ChequeSlipAndApprovalRowLocksLetForeignKeysThrough(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, inv := b.invoicedAndOpen(lead)
	chq := b.cheque(lead, false, o)
	bank := uuid.NewString()
	create, _, _ := b.slips(b.tx, bank)
	slip, err := create.Handle(b.ctx, command.CreateDepositSlipCommand{TenantID: b.tid, BankAccountID: bank, ChequeIDs: []string{chq.String()}, By: b.actor})
	require.NoError(t, err)
	approvalID := uuid.NewString()
	_, q := replicaOwner(t)
	require.NoError(t, q.OrdersIZSeedWriteOffRequest(b.ctx, ownerseed.OrdersIZSeedWriteOffRequestParams{
		ID: approvalID, TenantID: b.tid.String(), OrderID: o.ID().String(), InvoiceID: inv.ID().String(), MembershipID: b.actor.String(), CustomerLeadID: lead}))

	for _, row := range []struct {
		file, lock, id string
		keyShare       func(ctx context.Context, q *ownerseed.Queries, tenantID, id string) error
	}{
		{"sql/cheques.sql", "GetChequeForUpdate", chq.String(), func(ctx context.Context, q *ownerseed.Queries, tenantID, id string) error {
			_, err := q.OrdersIZKeyShareCheque(ctx, ownerseed.OrdersIZKeyShareChequeParams{TenantID: tenantID, ID: id})
			return err
		}},
		{"sql/deposit_slips.sql", "GetDepositSlipForUpdate", slip.String(), func(ctx context.Context, q *ownerseed.Queries, tenantID, id string) error {
			_, err := q.OrdersIZKeyShareDepositSlip(ctx, ownerseed.OrdersIZKeyShareDepositSlipParams{TenantID: tenantID, ID: id})
			return err
		}},
		{"sql/approval_requests.sql", "GetApprovalRequestForUpdate", approvalID, func(ctx context.Context, q *ownerseed.Queries, tenantID, id string) error {
			_, err := q.OrdersIZKeyShareApprovalRequest(ctx, ownerseed.OrdersIZKeyShareApprovalRequestParams{TenantID: tenantID, ID: id})
			return err
		}},
	} {
		// arch-test:serial — each row's writer, probe and second writer hold locks one after the other
		t.Run(row.lock, func(t *testing.T) {
			lock := pgtest.ShippedStatement(t, row.file, row.lock)
			begin := func() pgx.Tx {
				tx, err := b.pool.Begin(b.ctx)
				require.NoError(t, err)
				t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(b.ctx)) })
				rlstest.SetSessionTenant(t, b.ctx, tx, tenancy.ID(b.tid.String()))
				require.NoError(t, ownerseed.New(tx).OrdersIZLockTimeout200ms(b.ctx))
				return tx
			}
			writer := begin()
			_, err := writer.Exec(b.ctx, lock.SQL, b.tid.String(), row.id)
			require.NoError(t, err)

			err = row.keyShare(b.ctx, ownerseed.New(begin()), b.tid.String(), row.id)
			require.NoError(t, err, "a foreign-key check naming the row must not wait for its writer")

			_, err = begin().Exec(b.ctx, lock.SQL, b.tid.String(), row.id)
			var pgErr *pgconn.PgError
			require.ErrorAs(t, err, &pgErr, "a second writer of the same row waits for the first")
			require.Equal(t, "55P03", pgErr.Code, "lock_not_available")
		})
	}
}

// The money-lock record lives on the connection and belongs to the transaction that wrote it. On a pool of one
// connection, the next transaction runs on the same backend and must not inherit the lock its predecessor took,
// whether that one committed or rolled back: a refresh without the lock is refused.
func TestMoneyLock_RecordNeverOutlivesItsTransaction(t *testing.T) {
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
			b := newMoneyBooks(t)
			lead := uuid.NewString()
			o, _ := b.invoicedAndOpen(lead)

			cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
			require.NoError(t, err)
			cfg.MaxConns = 1
			pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
			require.NoError(t, err)
			t.Cleanup(pool.Close)
			txr := pg.NewTransactor(pool)
			locks := adapters.NewCustomerAccountRepository(pool, txr)
			backend := func(ctx context.Context) (pid int32, err error) {
				tx, _ := pg.TxFromContext(ctx)
				return ownerseed.New(tx).OrdersIZBackendPid(ctx)
			}

			var firstPID, secondPID int32
			first := txr.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) (err error) {
				if firstPID, err = backend(ctx); err != nil {
					return err
				}
				if err := locks.LockMoney(ctx, b.tid, lead); err != nil {
					return err
				}
				if err := adapters.RefreshReceivable(ctx, b.tid.String(), o.ID().String()); err != nil {
					return err
				}
				return tc.end
			})
			require.Equal(t, tc.end, first)

			err = txr.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) (err error) {
				if secondPID, err = backend(ctx); err != nil {
					return err
				}
				return adapters.RefreshReceivable(ctx, b.tid.String(), o.ID().String())
			})
			require.NotZero(t, firstPID)
			require.Equal(t, firstPID, secondPID, "both transactions ran on the one backend")
			require.ErrorIs(t, err, adapters.ErrMoneyLockNotHeld, "the next transaction on the same connection does not inherit the lock")
		})
	}
}

// Spec "Refunds" (Task 10): one invoice's credit is never both refunded and applied. An invoice overpaid by 2,000
// (outstanding −2,000): a refund of 2,000 on its order and an application of the same 2,000 to the customer's opening
// bill queue on the customer's money lock, both ways round; the second reads the credit the first left (none) and is
// refused (the refund exceeds_credit; the application exceeds_credit or source_not_credit, the invoice no longer a
// credit). 40P01 never; the invoice owes 0.
func TestMoneyLock_RefundAndApplicationOfOneInvoiceCreditQueue(t *testing.T) {
	t.Parallel()
	for _, refundFirst := range []bool{true, false} {
		name := map[bool]string{true: "the refund holds P", false: "the application holds P"}[refundFirst]
		// arch-test:serial — the two writers of one pair, one after the other: each holds a lock while RequireQueued watches it
		t.Run(name, func(t *testing.T) {
			b := newMoneyBooks(t)
			lead := uuid.NewString()
			o, inv := b.invoicedAndOpen(lead)
			b.clearedCheque(o, inv.GrandTotalPaise()-tokenPaise+2_000) // what it owes after its held token, and 2,000 more
			require.EqualValues(t, -2_000, b.receivableOf(inv.ID().String()).outstanding)
			bill := postOpening(t, b, lead, "OB-7", 10_000)
			refund := func(uow pg.UnitOfWork) error {
				_, err := command.NewRecordPaymentHandler(uow, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), adapters.NewPaymentRepository(b.pool, b.tx),
					adapters.NewOrderMoney(b.pool, b.tx), time.Now, adapters.NewPolicyReplicaRepository(b.pool, b.tx), b.newPayID).Handle(b.ctx, command.RecordPaymentCommand{TenantID: b.tid, OrderID: o.ID(),
					Kind: string(payment.KindRefund), Method: string(payment.MethodNEFT), AmountPaise: 2_000, RecordedByMembership: b.actor})
				return err
			}
			apply := func(uow pg.UnitOfWork) error {
				_, err := b.applyCredit(uow).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
					PartyID: lead, SourceKind: creditapplication.SourceInvoice, SourceID: inv.ID().String(),
					Lines: []creditapplication.Line{{TargetKind: creditapplication.TargetOpening, TargetID: bill, AmountPaise: 2_000}}})
				return err
			}
			var queued, first, second error
			if refundFirst {
				queued, first, second = pair(t, b, advisoryWait, refund, func() error { return apply(b.tx) })
			} else {
				queued, first, second = pair(t, b, advisoryWait, apply, func() error { return refund(b.tx) })
			}
			require.False(t, pg.IsDeadlock(first), "40P01: %v", first)
			require.False(t, pg.IsDeadlock(second), "40P01: %v", second)
			require.NoError(t, queued, "the second writer queues behind the first on the customer's money lock")
			require.NoError(t, first)
			if refundFirst {
				require.True(t, errors.Is(second, creditapplication.ErrExceedsCredit) || errors.Is(second, creditapplication.ErrSourceNotCredit),
					"the application finds the credit refunded: %v", second)
			} else {
				require.ErrorIs(t, second, creditapplication.ErrExceedsCredit, "the refund finds the credit applied")
			}
			require.Zero(t, b.receivableOf(inv.ID().String()).outstanding, "the credit went once")
		})
	}
}

// F3a (Task 10, R1): an order cancel takes the order's lock, then the customer's money lock; a cheque clearance of the
// customer takes the money lock. Clearance first (a cheque allocated to the order): the cancel holds O and waits for P,
// then reads the money the clearance left (a payment, no cheque in hand) and asks for the person's choice (errors.money
// required), cancelling nothing. Cancel first (nothing on the order): the clearance of a cheque for the customer's other
// order queues on P and both commit. 40P01 never.
func TestMoneyLock_CancelOrderAndChequeClearanceOfItsCustomerQueue(t *testing.T) {
	t.Parallel()
	for _, cancelFirst := range []bool{true, false} {
		name := map[bool]string{true: "the cancel holds O and P", false: "the clearance holds P"}[cancelFirst]
		// arch-test:serial — the two writers of one pair, one after the other: each holds a lock while RequireQueued watches it
		t.Run(name, func(t *testing.T) {
			b := newMoneyBooks(t)
			lead := uuid.NewString()
			o := b.newOrder(lead)
			chequeFor := o
			if cancelFirst {
				chequeFor = b.newOrder(lead)
			}
			chq := b.chequeOf(lead, true, 5_000, chequeFor)
			clear := func(uow pg.UnitOfWork) error {
				return b.clearCheque(uow).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: chq, By: b.actor})
			}
			cancel := func(uow pg.UnitOfWork) error { return b.cancelOrder(uow, o, "", nil) }
			if cancelFirst {
				queued, e1, e2 := pair(t, b, advisoryWait, cancel, func() error { return clear(b.tx) })
				requireQueuedNoDeadlock(t, queued, e1, e2)
				require.Equal(t, order.StateCancelled, b.reload(o).State())
				return
			}
			queued, first, second := pair(t, b, advisoryWait, clear, func() error { return cancel(b.tx) })
			require.False(t, pg.IsDeadlock(first), "40P01: %v", first)
			require.False(t, pg.IsDeadlock(second), "40P01: %v", second)
			require.NoError(t, queued, "the cancel holds the order and queues behind the clearance on the customer's money lock")
			require.NoError(t, first)
			var field *command.FieldError
			require.ErrorAs(t, second, &field, "the cancel sees the cleared cheque's money and asks the person")
			require.Equal(t, "money", field.Field)
			require.Equal(t, order.StateQuotationApproved, b.reload(o).State(), "not cancelled")
		})
	}
}

// tokenPaise is the token a customer pays on an order in these fixtures (the http payToken pays the same).
const tokenPaise = int64(25_000)

// storedToken stores, for the stored order id, the receipt that paid its token as the token saga leaves it once the
// order took it and before its invoice's money step: tokenPaise earmarked to the order and held (whole on account; the
// order's money, never the customer's credit to apply), written under the customer's money lock as
// [command.HoldEarmarkHandler] leaves it, and answers the ref the order takes it by ([order.Order.RecordToken], the
// accept). Money received by hand is a receipt since the hand token route retired (plan 2 Task 13), so an order reaches
// token_paid only by a ref; the invoice's money step ([moneyBooks.openReceivable]) applies the held token to the
// invoice, with its application, as production does.
func storedToken(t *testing.T, tid tenancy.ID, id order.ID) order.TokenRef {
	t.Helper()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	var ref order.TokenRef
	require.NoError(t, underOrderMoneyLock(t, tx, tid, id.String(), func(ctx context.Context) error {
		o, err := adapters.NewOrderRepository(pool, tx).GetByID(ctx, tid, id)
		if err != nil {
			return err
		}
		r, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: tid, NumberSeq: 1_000_000 + nextDocSeq(),
			CustomerLeadID: o.CustomerLeadID().String(), AmountPaise: tokenPaise, Method: payment.MethodUPI, ReceivedOn: nowUTC(), OrderID: id.String(),
			By: memberid.ID(uuid.NewString()), Now: nowUTC()})
		if err != nil {
			return err
		}
		r.HoldEarmark(nowUTC())
		ref = order.TokenRef{Kind: order.TokenReceipt, ID: r.ID().String()}
		return adapters.NewReceiptRepository(pool, tx).Add(ctx, r)
	}))
	return ref
}

// Two credit notes that each fit the invoice alone cannot both be minted: the second queues and counts the first.
func TestMoneyLock_ConcurrentCreditNotesCannotExceedTheInvoice(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	_, inv := b.invoicedAndOpen(uuid.NewString())
	cmd := b.creditNoteOn(inv)
	cmd.Lines[0].TaxablePaise = inv.TaxLines()[0].TaxableValuePaise
	note := func(uow pg.UnitOfWork) error {
		_, err := b.mintCreditNote(uow).Handle(b.ctx, cmd)
		return err
	}

	queued, first, second := pair(t, b, advisoryWait, note, func() error { return note(b.tx) })

	require.NoError(t, queued, "the second note queues behind the first on the customer's money lock")
	require.NoError(t, first)
	require.ErrorIs(t, second, creditnote.ErrExceedsInvoice)
	notes, err := adapters.NewCreditNoteRepository(b.pool, b.tx).ListByInvoice(b.ctx, b.tid, inv.ID())
	require.NoError(t, err)
	require.Len(t, notes, 1)
}
