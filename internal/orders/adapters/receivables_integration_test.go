//go:build integration

// arch-test:no-timeout-needed — per-test clone database; seeding is a bounded loop of short txs.
// arch-test:sql-contract — the receivables projection and the Home reads over it, on real Postgres under RLS.
// arch-test:raw-sql-reason — the lock test takes, as a second transaction, the KEY SHARE lock a
//   foreign-key insert takes; no repository statement takes it explicitly.

package adapters_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

// addPayment writes a payment of kind on the order at the moment at, under its customer's money lock. Money received on
// an order is a cheque's since the hand full payment retired (plan 2 Task 13): a full payment is the clearance's line of a
// cheque of the customer, received, deposited and cleared that day and allocated to the order, written beside it. A cheque
// return names such a cheque too.
func addPayment(t *testing.T, repo *adapters.PaymentRepository, tid tenant.ID, orderID string, kind payment.Kind, paise int64, at time.Time) {
	t.Helper()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	by := membership.ID(uuid.NewString())
	require.NoError(t, underOrderMoneyLock(t, tx, tid, orderID, func(ctx context.Context) error {
		in := payment.NewInput{ID: payment.ID(uuid.NewString()), TenantID: tid, OrderID: order.ID(orderID), Kind: kind, Method: payment.MethodUPI,
			AmountPaise: paise, ReceivedAt: at, RecordedAt: at, RecordedByMembership: by}
		if kind == payment.KindFull || kind == payment.KindChequeReturn {
			id, err := clearedChequeLine(ctx, pool, tx, tid, orderID, paise, at, by)
			if err != nil {
				return err
			}
			in.Method, in.ChequeID, in.ChequePresentation = payment.MethodCheque, id, 1
		}
		p, err := payment.New(in)
		if err != nil {
			return err
		}
		return repo.Add(ctx, p)
	}))
}

// clearedChequeLine stores, in the transaction on ctx (under the customer's money lock), a cheque of the order's customer
// for paise allocated to the order, received, deposited and cleared on the day of at, and returns its id: the cheque a
// full payment of that clearance names.
func clearedChequeLine(ctx context.Context, pool *pgxpool.Pool, tx *pg.Transactor, tid tenant.ID, orderID string, paise int64, at time.Time,
	by membership.ID) (string, error) {
	o, err := adapters.NewOrderRepository(pool, tx).GetByID(ctx, tid, order.ID(orderID))
	if err != nil {
		return "", err
	}
	day := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
	c, err := cheque.New(cheque.NewInput{ID: cheque.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: o.CustomerLeadID().String(),
		Number: fmt.Sprintf("%06d", chequeSeq.Add(1)%1_000_000), DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", AmountPaise: paise,
		ChequeDate: day, ReceivedOn: day, Allocations: []cheque.Allocation{{OrderID: orderID, AmountPaise: paise, By: by}}, CreatedBy: by, Now: at})
	if err != nil {
		return "", err
	}
	if err := c.Deposit(day); err != nil {
		return "", err
	}
	if err := c.Clear(day); err != nil {
		return "", err
	}
	if err := adapters.NewChequeRepository(pool, tx).Add(ctx, c); err != nil {
		return "", err
	}
	return c.ID().String(), nil
}

// What customers owe is kept as a projection written in the same transaction as the
// invoice, the payment and the credit note, so the Home never scans every invoice.
func TestReceivables_FollowInvoicePaymentsAndCreditNotes_AndAgeByDefaultTerms(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	facts := adapters.NewHomeFacts(pool, tx)
	payments := adapters.NewPaymentRepository(pool, tx)
	notes := adapters.NewCreditNoteRepository(pool, tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())

	invID := seedInvoiceGraph(t, tx, tid, actor)
	seedInvoiceGraph(t, tx, other, actor)
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(t.Context(), tid, invID)
	require.NoError(t, err)
	total := inv.GrandTotalPaise()
	require.Positive(t, total)

	asOf := time.Date(2027, 1, 11, 0, 0, 0, 0, time.UTC) // the fixture invoice is due on 2027-01-01: 10 days past due
	read := func(t *testing.T) homefacts.Receivables {
		t.Helper()
		got, rerr := facts.Receivables(t.Context(), tenancy.ID(tid), homefacts.LeadRestriction{}, asOf, 3)
		require.NoError(t, rerr)
		return got
	}

	got := read(t)
	require.Equal(t, total, got.ToCollectPaise)
	require.Equal(t, total, got.OverduePaise, "40 days old against 30-day terms is overdue")
	require.Equal(t, total, got.Buckets.D1to30, "10 days past due")
	require.Equal(t, 10, int(asOf.Sub(got.Oldest[0].DueOn).Hours()/24), "the row carries the stored due date")
	require.EqualValues(t, 1, got.OpenInvoices)
	require.EqualValues(t, 1, got.OverdueInvoices)
	require.EqualValues(t, 1, got.OverdueCustomers)
	require.Zero(t, got.CustomersOver30, "only 10 days past due: not over 30")
	require.Len(t, got.Oldest, 1)
	require.Equal(t, inv.Number().String(), got.Oldest[0].InvoiceNumber)

	addPayment(t, payments, tid, inv.OrderID().String(), payment.KindFull, 1000, nowUTC())
	require.Equal(t, total-1000, read(t).ToCollectPaise, "a payment lowers what is owed")

	addPayment(t, payments, tid, inv.OrderID().String(), payment.KindRefund, 400, nowUTC())
	require.Equal(t, total-600, read(t).ToCollectPaise, "a refund puts money back on the invoice")

	require.NoError(t, mintNote(t, tx, notes, tid, invID, invoicenumber.KindCreditNote, 500))
	require.Equal(t, total-1100, read(t).ToCollectPaise, "a credit note lowers it too")

	notYet := asOf.AddDate(0, 0, -30) // 10 days old: owed but not due yet, in the first bucket
	young, err := facts.Receivables(t.Context(), tenancy.ID(tid), homefacts.LeadRestriction{}, notYet, 3)
	require.NoError(t, err)
	require.Equal(t, total-1100, young.ToCollectPaise)
	require.Zero(t, young.OverduePaise)
	require.Empty(t, young.Oldest)
	require.Equal(t, total-1100, young.Buckets.NotDue)

	none, err := facts.Receivables(t.Context(), tenancy.ID(tid), homefacts.LeadRestriction{Restricted: true}, asOf, 3)
	require.NoError(t, err)
	require.Zero(t, none.ToCollectPaise, "a restricted scope with no leads reaches nothing")

	addPayment(t, payments, tid, inv.OrderID().String(), payment.KindFull, total-1100, nowUTC())
	require.Zero(t, read(t).ToCollectPaise, "a paid invoice leaves the receivables")
}

// Review RG1-M2, plan 2 T3 (R3): the order's row lock (FOR NO KEY UPDATE, every order writer's) serialises the order's
// writers against each other and against nothing else: a foreign-key insert of a money row of the order (a payment, a
// write-off, an allocation, which takes a KEY SHARE lock on it) does not queue behind an order transaction.
func TestReceivables_TheOrderLock_SerialisesTheWritersOnly(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	ctx := t.Context()
	tid := tenant.ID(uuid.NewString())
	o := seedOrderAt(t, adapters.NewOrderRepository(pool, pg.NewTransactor(pool)), tid, uuid.NewString(), nowUTC())
	lock := pgtest.ShippedStatement(t, "sql/orders.sql", "GetOrderByIDForUpdate")
	args := []any{o.ID().String()}
	begin := func() pgx.Tx {
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
		rlstest.SetSessionTenant(t, ctx, tx, tid.String())
		_, err = tx.Exec(ctx, "SET LOCAL lock_timeout = '200ms'")
		require.NoError(t, err)
		return tx
	}

	writer := begin()
	_, err := writer.Exec(ctx, lock.SQL, args...)
	require.NoError(t, err)

	child := begin()
	_, err = child.Exec(ctx, `SELECT 1 FROM orders.orders WHERE tenant_id = $1 AND id = $2 FOR KEY SHARE`, tid.String(), o.ID().String())
	require.NoError(t, err, "a foreign-key check of a money row must not wait for the order writer")

	second := begin()
	_, err = second.Exec(ctx, lock.SQL, args...)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr, "a second writer of the same order waits for the first")
	require.Equal(t, "55P03", pgErr.Code, "lock_not_available")
}
