//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; every call is a short transaction.
// arch-test:sql-contract — opening receivables in the receivables projection, ageing, balances, exposure and payments on real Postgres under RLS.

package adapters_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// openingAt is one opening entry of a customer: open paise owed (negative: an opening credit) due on due.
type openingAt struct {
	due  string
	open int64
}

// postOpenings posts the customer's openings in one AddMany (one import chunk) and returns their ids in
// the order given.
func postOpenings(t *testing.T, repo *adapters.OpeningReceivableRepository, tid tenant.ID, lead string, entries ...openingAt) []openingreceivable.ID {
	t.Helper()
	rs := make([]*openingreceivable.OpeningReceivable, 0, len(entries))
	for i, e := range entries {
		due := date(t, e.due)
		kind, number := openingreceivable.KindBill, "OLD-"+string(rune('A'+i))
		if e.open < 0 {
			kind, number = openingreceivable.KindDifference, ""
		}
		o, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead, Kind: kind, Number: number,
			BillDate: due.AddDate(0, 0, -30), DueOn: due, TermsDays: 30, OpenPaise: e.open, ImportID: uuid.NewString(),
			Actor: membership.ID(uuid.NewString()), Now: nowUTC(),
		})
		require.NoError(t, err)
		rs = append(rs, o)
	}
	require.NoError(t, repo.AddMany(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), tid, rs))
	ids := make([]openingreceivable.ID, len(rs))
	for i, o := range rs {
		ids[i] = o.ID()
	}
	return ids
}

func date(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, s)
	require.NoError(t, err)
	return d
}

// An opening bill counts like an invoice: due 2026-05-10 and read on 2026-06-20 it is 41 days past due,
// in the 31-60 bucket of the Home and in the receivables list's 31-60 range, with its document kind and id.
func TestReceivables_OpeningBillAgesLikeAnInvoice(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, lead := tenant.ID(uuid.NewString()), uuid.NewString()
	ids := postOpenings(t, adapters.NewOpeningReceivableRepository(pool, tx), tid, lead, openingAt{"2026-05-10", 80_000})
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	today := date(t, "2026-06-20")

	home, err := adapters.NewHomeFacts(pool, tx).Receivables(ctx, tenancy.ID(tid.String()), homefacts.LeadRestriction{}, today, 5)
	require.NoError(t, err)
	require.Equal(t, int64(80_000), home.ToCollectPaise)
	require.Equal(t, int64(80_000), home.OverduePaise)
	require.Equal(t, homefacts.ReceivableBuckets{D31to60: 80_000}, home.Buckets)
	// preflight M4: the Home's oldest-overdue list shows it too, as the opening it opens
	require.Equal(t, []homefacts.ReceivableRow{{OpeningReceivableID: ids[0].String(), InvoiceNumber: "OLD-A", CustomerLeadID: lead,
		DueOn: date(t, "2026-05-10"), OutstandingPaise: 80_000}}, home.Oldest)

	from, to := today.AddDate(0, 0, -60), today.AddDate(0, 0, -31)
	rows, err := adapters.NewReceivableStore(pool, tx).ListOpen(ctx, tid, query.ReceivableFilter{DueFrom: &from, DueTo: &to}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, query.DocumentOpening, rows[0].DocumentKind)
	require.Equal(t, ids[0].String(), rows[0].DocumentID)
	require.Equal(t, ids[0].String(), rows[0].OpeningReceivableID)
	require.Empty(t, rows[0].InvoiceID)
	require.Empty(t, rows[0].OrderID)
	require.Equal(t, "OLD-A", rows[0].InvoiceNumber)
	require.Equal(t, int64(80_000), rows[0].OutstandingPaise)
	require.Zero(t, rows[0].CreditAppliedPaise)

	ex, err := adapters.NewCustomerAccountRepository(pool, tx).Exposure(ctx, tid, lead, today)
	require.NoError(t, err)
	require.Equal(t, int64(80_000), ex.ReceivablePaise)
	require.Equal(t, int64(80_000), ex.OverduePaise)
	require.NotNil(t, ex.OldestDueOn)
	require.Equal(t, "2026-05-10", ex.OldestDueOn.Format(time.DateOnly))

	other := tenant.ID(uuid.NewString())
	none, err := adapters.NewReceivableStore(pool, tx).ListOpen(tenancy.WithID(t.Context(), tenancy.ID(other.String())), other, query.ReceivableFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, none, "another company sees none of it")
}

// An opening credit (an advance received) nets the customer's balance and credit exposure, but is never
// aged or listed, and it does not cover an invoice: the invoice ages whole.
func TestReceivables_OpeningCreditNetsTheBalanceAndExposureButIsNotAged(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	invID := seedInvoiceGraph(t, tx, tid, actor) // due 2027-01-01
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	require.NoError(t, err)
	o, err := adapters.NewOrderRepository(pool, tx).GetByID(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	lead := o.CustomerLeadID().String()
	postOpenings(t, adapters.NewOpeningReceivableRepository(pool, tx), tid, lead, openingAt{"2026-03-01", -30_000})
	billed := inv.GrandTotalPaise()
	after := date(t, "2027-01-20") // 19 days past the invoice's due date

	ex, err := adapters.NewCustomerAccountRepository(pool, tx).Exposure(ctx, tid, lead, after)
	require.NoError(t, err)
	require.Equal(t, billed-30_000, ex.ReceivablePaise, "the credit nets the exposure")
	require.Equal(t, billed, ex.OverduePaise, "the invoice ages whole")
	require.Equal(t, "2027-01-01", ex.OldestDueOn.Format(time.DateOnly))

	list, err := adapters.NewCustomerAccountRepository(pool, tx).ListAccounts(ctx, tid, query.CustomerAccountFilter{OverdueBefore: after}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, billed-30_000, list[0].OutstandingPaise, "the credit nets the balance")
	require.Equal(t, billed, list[0].OverduePaise)

	home, err := adapters.NewHomeFacts(pool, tx).Receivables(ctx, tenancy.ID(tid.String()), homefacts.LeadRestriction{}, after, 5)
	require.NoError(t, err)
	require.Equal(t, billed, home.ToCollectPaise, "a credit is never aged")
	require.Equal(t, homefacts.ReceivableBuckets{D1to30: billed}, home.Buckets)
	require.Equal(t, int64(1), home.OpenInvoices)

	rows, err := adapters.NewReceivableStore(pool, tx).ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1, "the credit is not listed")
	require.Equal(t, query.DocumentInvoice, rows[0].DocumentKind)
	require.Equal(t, invID.String(), rows[0].InvoiceID)

	// A customer with only a credit is listed among those who owe nothing, its balance negative.
	alone := uuid.NewString()
	postOpenings(t, adapters.NewOpeningReceivableRepository(pool, tx), tid, alone, openingAt{"2026-03-01", -5_000})
	list, err = adapters.NewCustomerAccountRepository(pool, tx).ListAccounts(ctx, tid, query.CustomerAccountFilter{OverdueBefore: after}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, alone, list[1].CustomerLeadID)
	require.Equal(t, int64(-5_000), list[1].OutstandingPaise)
	require.Nil(t, list[1].OldestDueOn)
}

// Preflight m16: an opening credit covers its customer's open opening receivables, oldest first, read-side.
// A credit of 1,000 against bills of 600 (older) and 800 leaves the ageing showing 0 and 400; the list, the
// customers list, the exposure and the opening's own figures agree.
func TestReceivables_OpeningCreditCoversTheOldestOpeningsFirst(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, lead := tenant.ID(uuid.NewString()), uuid.NewString()
	ids := postOpenings(t, adapters.NewOpeningReceivableRepository(pool, tx), tid, lead,
		openingAt{"2026-04-01", 60_000}, openingAt{"2026-05-10", 80_000}, openingAt{"2026-02-01", -100_000})
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	today := date(t, "2026-06-20") // the 600 is 80 days past due (61-90), the 800 41 days (31-60)

	home, err := adapters.NewHomeFacts(pool, tx).Receivables(ctx, tenancy.ID(tid.String()), homefacts.LeadRestriction{}, today, 5)
	require.NoError(t, err)
	require.Equal(t, homefacts.ReceivableBuckets{D31to60: 40_000}, home.Buckets, "0 in 61-90, 400 in 31-60")
	require.Equal(t, int64(40_000), home.ToCollectPaise)
	require.Equal(t, int64(1), home.OpenInvoices, "the covered bill is not counted")

	store := adapters.NewReceivableStore(pool, tx)
	rows, err := store.ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, ids[1].String(), rows[0].DocumentID)
	require.Equal(t, int64(40_000), rows[0].OutstandingPaise)
	require.Equal(t, int64(40_000), rows[0].CreditAppliedPaise)

	accounts := adapters.NewCustomerAccountRepository(pool, tx)
	ex, err := accounts.Exposure(ctx, tid, lead, today)
	require.NoError(t, err)
	require.Equal(t, int64(40_000), ex.ReceivablePaise)
	require.Equal(t, int64(40_000), ex.OverduePaise)
	require.Equal(t, "2026-05-10", ex.OldestDueOn.Format(time.DateOnly), "the covered bill is not the oldest owed")
	list, err := accounts.ListAccounts(ctx, tid, query.CustomerAccountFilter{OverdueBefore: today}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, int64(40_000), list[0].OutstandingPaise)
	require.Equal(t, int64(40_000), list[0].OverduePaise)
	require.Equal(t, "2026-05-10", list[0].OldestDueOn.Format(time.DateOnly))

	for i, want := range []query.OpeningFigures{
		{OutstandingPaise: 60_000, CreditAppliedPaise: 60_000},
		{OutstandingPaise: 80_000, CreditAppliedPaise: 40_000},
		{OutstandingPaise: -100_000},
	} {
		got, err := store.OpeningFigures(ctx, tid, ids[i])
		require.NoError(t, err)
		require.Equal(t, want, got, "opening %d", i)
	}
}

// A receipt against an opening receivable is a payment row that names it (no order); the receivable's
// outstanding moves in the same transaction, a refund puts it back, and an unknown opening (or another
// company's) is refused with nothing written. A cheque never pays one (ruling 17).
func TestRecordPayment_AgainstAnOpeningReceivable(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, lead := tenant.ID(uuid.NewString()), uuid.NewString()
	actor := membership.ID(uuid.NewString())
	openings := adapters.NewOpeningReceivableRepository(pool, tx)
	ids := postOpenings(t, openings, tid, lead, openingAt{"2026-05-10", 80_000})
	payments := adapters.NewPaymentRepository(pool, tx)
	store := adapters.NewReceivableStore(pool, tx)
	record := command.NewRecordPaymentHandler(adapters.NewOrderRepository(pool, tx), openings, payments, nowUTC, func() payment.ID { return payment.ID(uuid.NewString()) })
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	pay := func(tid tenant.ID, kind, method string, amount int64) (command.RecordPaymentResult, error) {
		return record.Handle(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), command.RecordPaymentCommand{
			TenantID: tid, OpeningReceivableID: ids[0], Kind: kind, Method: method, AmountPaise: amount, RecordedByMembership: actor,
		})
	}

	res, err := pay(tid, "full", "neft", 30_000)
	require.NoError(t, err)
	got, err := store.OpeningFigures(ctx, tid, ids[0])
	require.NoError(t, err)
	require.Equal(t, query.OpeningFigures{ReceivedPaise: 30_000, OutstandingPaise: 50_000}, got)

	_, err = pay(tid, "refund", "neft", 10_000)
	require.NoError(t, err)
	got, err = store.OpeningFigures(ctx, tid, ids[0])
	require.NoError(t, err)
	require.Equal(t, query.OpeningFigures{ReceivedPaise: 20_000, OutstandingPaise: 60_000}, got)

	ps, err := payments.ListByOpeningReceivable(ctx, tid, ids[0])
	require.NoError(t, err)
	require.Len(t, ps, 2)
	for _, p := range ps {
		require.Equal(t, ids[0], p.OpeningReceivableID())
		require.Empty(t, p.OrderID())
	}
	byID, err := payments.GetByID(ctx, tid, res.PaymentID)
	require.NoError(t, err)
	require.Equal(t, ids[0], byID.OpeningReceivableID())

	_, err = pay(tenant.ID(uuid.NewString()), "full", "neft", 100)
	require.ErrorIs(t, err, openingreceivable.ErrNotFound, "another company's opening")
	_, err = pay(tid, "full", "cheque", 100)
	require.ErrorIs(t, err, payment.ErrChequeUseRegister)
	ps, err = payments.ListByOpeningReceivable(ctx, tid, ids[0])
	require.NoError(t, err)
	require.Len(t, ps, 2, "nothing written by a refusal")
}

// Review m4: an overpaid opening behaves as an overpaid order always has. Neither is refused; the excess is
// not a credit: it nets nothing, covers no other opening, and the overpaid document is neither listed nor
// aged. A receipt against an opening credit does not grow the credit beyond what was imported.
func TestRecordPayment_AnOverpaidOpeningIsIgnoredLikeAnOverpaidOrder(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	invID := seedInvoiceGraph(t, tx, tid, actor) // due 2027-01-01
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	require.NoError(t, err)
	orders := adapters.NewOrderRepository(pool, tx)
	o, err := orders.GetByID(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	lead := o.CustomerLeadID().String()
	openings := adapters.NewOpeningReceivableRepository(pool, tx)
	ids := postOpenings(t, openings, tid, lead, openingAt{"2026-04-01", 60_000}, openingAt{"2026-05-10", 80_000})
	record := command.NewRecordPaymentHandler(orders, openings, adapters.NewPaymentRepository(pool, tx), nowUTC, func() payment.ID { return payment.ID(uuid.NewString()) })
	pay := func(cmd command.RecordPaymentCommand) {
		t.Helper()
		cmd.TenantID, cmd.Kind, cmd.Method, cmd.RecordedByMembership = tid, "full", "neft", actor
		_, err := record.Handle(ctx, cmd)
		require.NoError(t, err, "an overpayment is recorded, never refused")
	}
	pay(command.RecordPaymentCommand{OrderID: inv.OrderID(), AmountPaise: inv.GrandTotalPaise() + 5_000})
	pay(command.RecordPaymentCommand{OpeningReceivableID: ids[0], AmountPaise: 100_000})
	after := date(t, "2027-01-20")

	store := adapters.NewReceivableStore(pool, tx)
	got, err := store.OpeningFigures(ctx, tid, ids[0])
	require.NoError(t, err)
	require.Equal(t, query.OpeningFigures{ReceivedPaise: 100_000, OutstandingPaise: -40_000}, got)
	got, err = store.OpeningFigures(ctx, tid, ids[1])
	require.NoError(t, err)
	require.Equal(t, query.OpeningFigures{OutstandingPaise: 80_000}, got, "the excess covers no other opening")

	rows, err := store.ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1, "neither overpaid document is listed")
	require.Equal(t, ids[1].String(), rows[0].DocumentID)
	require.Equal(t, int64(80_000), rows[0].OutstandingPaise)
	require.Zero(t, rows[0].CreditAppliedPaise)

	accounts := adapters.NewCustomerAccountRepository(pool, tx)
	ex, err := accounts.Exposure(ctx, tid, lead, after)
	require.NoError(t, err)
	require.Equal(t, int64(80_000), ex.ReceivablePaise, "neither excess nets the exposure")
	require.Equal(t, "2026-05-10", ex.OldestDueOn.Format(time.DateOnly))
	list, err := accounts.ListAccounts(ctx, tid, query.CustomerAccountFilter{OverdueBefore: after}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, int64(80_000), list[0].OutstandingPaise, "neither excess nets the balance")

	home, err := adapters.NewHomeFacts(pool, tx).Receivables(ctx, tenancy.ID(tid.String()), homefacts.LeadRestriction{}, after, 5)
	require.NoError(t, err)
	require.Equal(t, int64(80_000), home.ToCollectPaise)
	require.Equal(t, int64(1), home.OpenInvoices)

	// A credit of 300 that is paid into stays a credit of 300: it covers 300 of the 500 bill, not 400.
	tid2, lead2 := tenant.ID(uuid.NewString()), uuid.NewString()
	ctx2 := tenancy.WithID(t.Context(), tenancy.ID(tid2.String()))
	ids2 := postOpenings(t, openings, tid2, lead2, openingAt{"2026-02-01", -30_000}, openingAt{"2026-04-01", 50_000})
	_, err = record.Handle(ctx2, command.RecordPaymentCommand{TenantID: tid2, OpeningReceivableID: ids2[0], Kind: "full", Method: "neft",
		AmountPaise: 10_000, RecordedByMembership: actor})
	require.NoError(t, err)
	ex, err = accounts.Exposure(ctx2, tid2, lead2, after)
	require.NoError(t, err)
	require.Equal(t, int64(20_000), ex.ReceivablePaise)
	rows, err = store.ListOpen(ctx2, tid2, query.ReceivableFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, int64(20_000), rows[0].OutstandingPaise)
	require.Equal(t, int64(30_000), rows[0].CreditAppliedPaise)
}

// The credit gate counts what a customer owed at the cut-over: a 100,800 order alone fits a 150,000
// limit, but not on top of a 100,000 opening bill.
func TestCreditGate_CountsOpeningReceivables(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, lead := tenant.ID(uuid.NewString()), uuid.NewString()
	actor := membership.ID(uuid.NewString())
	storeCreditPolicy(t, tx, tid, 150_000)
	orders := adapters.NewOrderRepository(pool, tx)
	accounts := adapters.NewCustomerAccountRepository(pool, tx)
	confirm := command.NewConfirmOrderHandler(tx, orders, adapters.NewQuotationRepository(pool, tx), adapters.NewPaymentRepository(pool, tx),
		adapters.NewOutboxEnqueuer(), accounts, accounts, adapters.NewPolicyReplicaRepository(pool, tx), time.Now)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))

	postOpenings(t, adapters.NewOpeningReceivableRepository(pool, tx), tid, lead, openingAt{"2027-12-01", 100_000})
	_, err := confirm.Handle(ctx, command.ConfirmOrderCommand{TenantID: tid, OrderID: tokenPaidOrder(t, tx, tid, lead, actor), ConfirmedByMembership: actor})
	var hold *command.CreditHoldError
	require.ErrorAs(t, err, &hold)
	require.Equal(t, []customeraccount.Reason{customeraccount.ReasonOverLimit}, hold.Reasons)

	fresh := uuid.NewString()
	_, err = confirm.Handle(ctx, command.ConfirmOrderCommand{TenantID: tid, OrderID: tokenPaidOrder(t, tx, tid, fresh, actor), ConfirmedByMembership: actor})
	require.NoError(t, err, "the same order of a customer who owed nothing goes through")
}

// An import LeadKart staff run inside the company's operator scope names the operator's person, not a
// membership (ADR 0080, preflight H1): the opening and its receivable row store it, and it reads back.
func TestOpeningReceivables_AStaffImportNamesTheOperator(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOpeningReceivableRepository(pool, tx)
	tid, lead, operator := tenant.ID(uuid.NewString()), uuid.NewString(), uuid.NewString()
	o, err := openingreceivable.New(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead, Kind: openingreceivable.KindBill,
		Number: "OLD-9", BillDate: date(t, "2026-04-01"), TermsDays: 15, OpenPaise: 12_345, ImportID: uuid.NewString(),
		OperatorPersonID: operator, Now: nowUTC(),
	})
	require.NoError(t, err)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	require.NoError(t, repo.AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{o}))

	got, err := repo.GetByID(ctx, tid, o.ID())
	require.NoError(t, err)
	require.Empty(t, got.CreatedBy())
	require.Equal(t, operator, got.OperatorPersonID())
	require.Equal(t, "2026-04-16", got.DueOn().Format(time.DateOnly), "bill date plus the terms")
	require.Equal(t, "OLD-9", got.Number())

	_, err = repo.GetByID(ctx, tid, openingreceivable.ID(uuid.NewString()))
	require.ErrorIs(t, err, openingreceivable.ErrNotFound)
	_, err = repo.GetByID(tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString())), tenant.ID(uuid.NewString()), o.ID())
	require.ErrorIs(t, err, openingreceivable.ErrNotFound)
}

// An opening receivable is posted once per natural key (final review I1): a bill per (customer, number,
// bill date), a difference per customer. ListIDsByKey answers the posted ones by key; a second entry of
// a key is ErrDuplicate and posts nothing, its receivable neither.
func TestOpeningReceivables_ANaturalKeyIsPostedOnce(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOpeningReceivableRepository(pool, tx)
	tid, lead := tenant.ID(uuid.NewString()), uuid.NewString()
	ids := postOpenings(t, repo, tid, lead, openingAt{"2026-05-10", 80_000}, openingAt{"2026-04-01", -5_000})
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))

	billKey := openingreceivable.KeyOf(lead, openingreceivable.KindBill, "OLD-A", date(t, "2026-04-10"))
	diffKey := openingreceivable.KeyOf(lead, openingreceivable.KindDifference, "", time.Time{})
	got, err := repo.ListIDsByKey(ctx, tid, []openingreceivable.Key{billKey, diffKey,
		openingreceivable.KeyOf(lead, openingreceivable.KindBill, "OLD-A", date(t, "2025-04-10")),
		openingreceivable.KeyOf(uuid.NewString(), openingreceivable.KindDifference, "", time.Time{})})
	require.NoError(t, err)
	require.Equal(t, map[openingreceivable.Key]openingreceivable.ID{billKey: ids[0], diffKey: ids[1]}, got)

	for name, again := range map[string]openingAt{"the bill again": {"2026-05-10", 1_000}, "another difference": {"2026-06-01", -700}} {
		dup := mustOpening(t, tid, lead, again)
		err := repo.AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{dup})
		require.ErrorIs(t, err, openingreceivable.ErrDuplicate, name)
		_, err = repo.GetByID(ctx, tid, dup.ID())
		require.ErrorIs(t, err, openingreceivable.ErrNotFound, "%s: nothing posted twice", name)
	}
}

// mustOpening is postOpenings' first entry for e: a bill OLD-A, or a difference when e.open < 0.
func mustOpening(t *testing.T, tid tenant.ID, lead string, e openingAt) *openingreceivable.OpeningReceivable {
	t.Helper()
	due := date(t, e.due)
	kind, number := openingreceivable.KindBill, "OLD-A"
	if e.open < 0 {
		kind, number = openingreceivable.KindDifference, ""
	}
	o, err := openingreceivable.New(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead, Kind: kind, Number: number,
		BillDate: due.AddDate(0, 0, -30), DueOn: due, TermsDays: 30, OpenPaise: e.open, ImportID: uuid.NewString(),
		Actor: membership.ID(uuid.NewString()), Now: nowUTC(),
	})
	require.NoError(t, err)
	return o
}

// importedOpening is one entry a workbook import landed under key, of customer lead.
func importedOpening(t *testing.T, tid tenant.ID, lead, key, number string) *openingreceivable.OpeningReceivable {
	t.Helper()
	origin, err := bulkimport.NewOrigin(uuid.New(), key)
	require.NoError(t, err)
	o, err := openingreceivable.NewImported(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead, Kind: openingreceivable.KindBill, Number: number,
		BillDate: date(t, "2026-04-10"), TermsDays: 30, OpenPaise: 100_000, Actor: membership.ID(uuid.NewString()), Now: nowUTC(),
	}, origin)
	require.NoError(t, err)
	return o
}

// A source key is on one entry of a company: a second landing of it is ErrSourceKeyTaken (a natural key
// clash stays ErrDuplicate) and posts nothing, the chunk's other entries included; another company may use
// the key. A landing is one orders.opening_receivables_posted event; the known keys answer each key's entry
// and the import that landed it.
func TestOpeningReceivableRepository_SourceKeyIsUnique(t *testing.T) {
	pool := ordersPool(t)
	repo := adapters.NewOpeningReceivableRepository(pool, pg.NewTransactor(pool))
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	lead := uuid.NewString()
	first := importedOpening(t, tid, lead, "B1", "INV-1")
	require.NoError(t, repo.AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{first}))

	err := repo.AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{importedOpening(t, tid, lead, "B2", "INV-2"), importedOpening(t, tid, lead, "B1", "INV-3")})
	require.ErrorIs(t, err, openingreceivable.ErrSourceKeyTaken)
	err = repo.AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{importedOpening(t, tid, lead, "B9", "INV-1")})
	require.ErrorIs(t, err, openingreceivable.ErrDuplicate, "the natural key is its own clash")
	require.NoError(t, repo.AddMany(tenancy.WithID(t.Context(), tenancy.ID(other.String())), other,
		[]*openingreceivable.OpeningReceivable{importedOpening(t, other, uuid.NewString(), "B1", "INV-1")}), "another company may use the key")

	known, err := repo.ListIDsBySourceKeys(ctx, tid, []string{"B1", "B2"})
	require.NoError(t, err)
	require.Len(t, known, 1, "the refused chunk posted nothing")
	require.Equal(t, first.ID().String(), known["B1"].RecordID)
	require.Equal(t, first.Origin().ImportID, known["B1"].ImportID)

	got, err := repo.GetByID(ctx, tid, first.ID())
	require.NoError(t, err)
	require.Equal(t, first.Origin(), got.Origin(), "the origin survives the round trip")

	posted := 0
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) == integrationevents.TopicOpeningReceivablesPostedV1 &&
			strings.Contains(string(row.Message.Payload), tid.String()) {
			posted++
		}
	}
	require.Equal(t, 1, posted, "only the landing that committed left its event")
}

// onAccountReceipt is an on-account receipt of lead (lane OA): money the customer paid that the old books
// never set against a bill, dated date, with the voucher number (optional).
func onAccountReceipt(t *testing.T, tid tenant.ID, lead, number, date string, open int64) *openingreceivable.OpeningReceivable {
	t.Helper()
	d, err := time.Parse(time.DateOnly, date)
	require.NoError(t, err)
	o, err := openingreceivable.New(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead, Kind: openingreceivable.KindOnAccount,
		Number: number, BillDate: d, OpenPaise: open, ImportID: uuid.NewString(), Actor: membership.ID(uuid.NewString()), Now: nowUTC(),
	})
	require.NoError(t, err)
	return o
}

// An on-account receipt is posted once per (customer, number, date) when it has a number; two without one
// both stand, and a bill of the same number and date is another entry. It nets the customer's balance and
// exposure as a credit, is never listed, aged, overdue or alerted, and takes no payment.
func TestOpeningReceivables_AnOnAccountReceiptIsACreditOnTheCustomersAccount(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, lead := tenant.ID(uuid.NewString()), uuid.NewString()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	repo := adapters.NewOpeningReceivableRepository(pool, tx)
	bill := postOpenings(t, repo, tid, lead, openingAt{"2026-05-10", 80_000})[0]
	numbered := onAccountReceipt(t, tid, lead, "RCPT-1", "2026-03-05", -7_000)
	add := func(o *openingreceivable.OpeningReceivable) error {
		return repo.AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{o})
	}
	require.NoError(t, add(numbered))
	require.ErrorIs(t, add(onAccountReceipt(t, tid, lead, "RCPT-1", "2026-03-05", -1_000)), openingreceivable.ErrDuplicate, "a voucher is posted once")
	require.NoError(t, add(onAccountReceipt(t, tid, lead, "RCPT-1", "2026-03-06", -1_000)), "another date is another voucher")
	require.NoError(t, add(onAccountReceipt(t, tid, lead, "", "2026-03-05", -2_000)))
	require.NoError(t, add(onAccountReceipt(t, tid, lead, "", "2026-03-05", -2_000)), "without a number only the source key protects it")
	require.NoError(t, add(onAccountReceipt(t, tid, lead, "OLD-A", "2026-04-10", -500)), "a bill of the same number and date is another entry")
	credit := int64(7_000 + 1_000 + 2_000 + 2_000 + 500)

	key := openingreceivable.KeyOf(lead, openingreceivable.KindOnAccount, "RCPT-1", date(t, "2026-03-05"))
	unnumbered := openingreceivable.KeyOf(lead, openingreceivable.KindOnAccount, "", date(t, "2026-03-05"))
	got, err := repo.ListIDsByKey(ctx, tid, []openingreceivable.Key{key, unnumbered})
	require.NoError(t, err)
	require.Equal(t, map[openingreceivable.Key]openingreceivable.ID{key: numbered.ID()}, got, "an unnumbered entry has no natural key")

	today := date(t, "2026-06-20")
	accounts := adapters.NewCustomerAccountRepository(pool, tx)
	ex, err := accounts.Exposure(ctx, tid, lead, today)
	require.NoError(t, err)
	require.Equal(t, 80_000-credit, ex.ReceivablePaise, "the credit nets the exposure")
	list, err := accounts.ListAccounts(ctx, tid, query.CustomerAccountFilter{OverdueBefore: today}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, 80_000-credit, list[0].OutstandingPaise, "the credit nets the balance")

	// The credit covers the opening bill read-side (preflight m16), as any opening credit does; what is left
	// is listed and aged, and only the bill is.
	left := 80_000 - credit
	home, err := adapters.NewHomeFacts(pool, tx).Receivables(ctx, tenancy.ID(tid.String()), homefacts.LeadRestriction{}, today, 5)
	require.NoError(t, err)
	require.Equal(t, homefacts.ReceivableBuckets{D31to60: left}, home.Buckets)
	require.Len(t, home.Oldest, 1)
	require.Equal(t, bill.String(), home.Oldest[0].OpeningReceivableID)
	rows, err := adapters.NewReceivableStore(pool, tx).ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1, "an on-account receipt is never listed")
	require.Equal(t, bill.String(), rows[0].OpeningReceivableID)
	alerts, err := adapters.NewReceivableScanRepository(pool, tx).ListCandidates(t.Context(), uuid.MustParse(tid.String()), today, nil, 50)
	require.NoError(t, err)
	require.Len(t, alerts, 1, "an on-account receipt is never due")
	require.Equal(t, bill.String(), alerts[0].OpeningReceivableID)

	payments := adapters.NewPaymentRepository(pool, tx)
	record := command.NewRecordPaymentHandler(adapters.NewOrderRepository(pool, tx), repo, payments, nowUTC, func() payment.ID { return payment.ID(uuid.NewString()) })
	_, err = record.Handle(ctx, command.RecordPaymentCommand{TenantID: tid, OpeningReceivableID: numbered.ID(), Kind: "full", Method: "neft",
		AmountPaise: 100, RecordedByMembership: membership.ID(uuid.NewString())})
	require.ErrorIs(t, err, openingreceivable.ErrOnAccount)
	ps, err := payments.ListByOpeningReceivable(ctx, tid, numbered.ID())
	require.NoError(t, err)
	require.Empty(t, ps, "nothing written by a refusal")
	figures, err := adapters.NewReceivableStore(pool, tx).OpeningFigures(ctx, tid, numbered.ID())
	require.NoError(t, err)
	require.Equal(t, query.OpeningFigures{OutstandingPaise: -7_000}, figures)
}

// A bill without its number (MARG invoice type I; owner 2026-12-14) is posted, incomplete: it has no natural
// key, so two of one customer on one date both stand and ListIDsByKey answers neither; both are owed.
func TestOpeningReceivables_BillsWithoutANumberAllStand(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, lead := tenant.ID(uuid.NewString()), uuid.NewString()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	repo := adapters.NewOpeningReceivableRepository(pool, tx)
	numberless := func() *openingreceivable.OpeningReceivable {
		o, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead, Kind: openingreceivable.KindBill,
			BillDate: date(t, "2026-04-10"), TermsDays: 30, OpenPaise: 30_000, ImportID: uuid.NewString(),
			Actor: membership.ID(uuid.NewString()), Now: nowUTC(),
		})
		require.NoError(t, err)
		return o
	}
	first, second := numberless(), numberless()
	require.NoError(t, repo.AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{first}))
	require.NoError(t, repo.AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{second}), "only the source key protects it")

	got, err := repo.ListIDsByKey(ctx, tid, []openingreceivable.Key{first.Key()})
	require.NoError(t, err)
	require.Empty(t, got, "a bill without its number has no natural key")
	stored, err := repo.GetByID(ctx, tid, second.ID())
	require.NoError(t, err)
	require.Empty(t, stored.Number())
	require.Equal(t, first.MissingFields(), stored.MissingFields())

	ex, err := adapters.NewCustomerAccountRepository(pool, tx).Exposure(ctx, tid, lead, date(t, "2026-06-20"))
	require.NoError(t, err)
	require.Equal(t, int64(60_000), ex.ReceivablePaise, "both are owed")
}

// A bill imported without its number is filled once (lane OA round 1, owner 2026-12-14): a number another
// bill of the customer holds on that date is ErrDuplicate and changes nothing; a free one is stored, keys
// the bill from then on, and is the receivable's number the reminders name.
func TestOpeningReceivables_ABillWithoutANumberIsFilledOnce(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, lead := tenant.ID(uuid.NewString()), uuid.NewString()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	repo := adapters.NewOpeningReceivableRepository(pool, tx)
	bill := func(number string) *openingreceivable.OpeningReceivable {
		o, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead, Kind: openingreceivable.KindBill,
			Number: number, BillDate: date(t, "2026-04-10"), TermsDays: 30, OpenPaise: 30_000, ImportID: uuid.NewString(),
			Actor: membership.ID(uuid.NewString()), Now: nowUTC(),
		})
		require.NoError(t, err)
		return o
	}
	numberless, taken := bill(""), bill("INV-9")
	require.NoError(t, repo.AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{numberless, taken}))
	fill := func(number string) error {
		return repo.UpdateByID(ctx, tid, numberless.ID(), func(o *openingreceivable.OpeningReceivable) (bool, error) {
			return o.FillNumber(number)
		})
	}

	require.ErrorIs(t, fill("INV-9"), openingreceivable.ErrDuplicate, "the customer's bill INV-9 of that date")
	got, err := repo.GetByID(ctx, tid, numberless.ID())
	require.NoError(t, err)
	require.Empty(t, got.Number(), "the refused fill changed nothing")

	require.NoError(t, fill("INV-10"))
	got, err = repo.GetByID(ctx, tid, numberless.ID())
	require.NoError(t, err)
	require.Equal(t, "INV-10", got.Number())
	require.Empty(t, got.MissingFields())
	ids, err := repo.ListIDsByKey(ctx, tid, []openingreceivable.Key{got.Key()})
	require.NoError(t, err)
	require.Equal(t, map[openingreceivable.Key]openingreceivable.ID{got.Key(): numberless.ID()}, ids, "the number keys it now")
	require.ErrorIs(t, fill("INV-11"), completeness.ErrAlreadySet)
	require.ErrorIs(t, repo.UpdateByID(ctx, tid, openingreceivable.ID(uuid.NewString()),
		func(*openingreceivable.OpeningReceivable) (bool, error) { return true, nil }), openingreceivable.ErrNotFound)

	due, err := adapters.NewReceivableScanRepository(pool, tx).ListCandidates(t.Context(), uuid.MustParse(tid.String()), date(t, "2027-01-01"), nil, 10)
	require.NoError(t, err)
	numbers := map[string]string{}
	for _, c := range due {
		numbers[c.OpeningReceivableID] = c.InvoiceNumber
	}
	require.Equal(t, map[string]string{numberless.ID().String(): "INV-10", taken.ID().String(): "INV-9"}, numbers,
		"the receivable carries the filled number")
}

// ?missing=bill_number (lane OA round 1) lists the open opening bills imported without a number: never a
// numbered bill, never a difference (it has no number to miss), never an invoice.
func TestReceivables_MissingBillNumberListsTheBillsWithoutANumber(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, lead := tenant.ID(uuid.NewString()), uuid.NewString()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	post := func(kind openingreceivable.Kind, number string) openingreceivable.ID {
		o, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead, Kind: kind, Number: number,
			BillDate: date(t, "2026-04-10"), TermsDays: 30, OpenPaise: 30_000, ImportID: uuid.NewString(),
			Actor: membership.ID(uuid.NewString()), Now: nowUTC(),
		})
		require.NoError(t, err)
		require.NoError(t, adapters.NewOpeningReceivableRepository(pool, tx).AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{o}))
		return o.ID()
	}
	gap := post(openingreceivable.KindBill, "")
	post(openingreceivable.KindBill, "INV-1")
	post(openingreceivable.KindDifference, "")

	store := adapters.NewReceivableStore(pool, tx)
	all, err := store.ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, all, 3)
	gaps, err := store.ListOpen(ctx, tid, query.ReceivableFilter{MissingBillNumber: true}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, gaps, 1)
	require.Equal(t, gap.String(), gaps[0].OpeningReceivableID)
}

// The receivable scan reads what names an opening without a number (lane OA round 1): a bill imported
// without its number by its kind and bill date, the ledger difference by its kind; a numbered one by its
// number alone.
func TestReceivableScan_AnOpeningWithoutANumberCarriesItsKindAndDate(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, lead := tenant.ID(uuid.NewString()), uuid.NewString()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	post := func(kind openingreceivable.Kind, number string) string {
		o, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead, Kind: kind, Number: number,
			BillDate: date(t, "2026-04-10"), TermsDays: 30, OpenPaise: 30_000, ImportID: uuid.NewString(),
			Actor: membership.ID(uuid.NewString()), Now: nowUTC(),
		})
		require.NoError(t, err)
		require.NoError(t, adapters.NewOpeningReceivableRepository(pool, tx).AddMany(ctx, tid, []*openingreceivable.OpeningReceivable{o}))
		return o.ID().String()
	}
	gap, diff, numbered := post(openingreceivable.KindBill, ""), post(openingreceivable.KindDifference, ""), post(openingreceivable.KindBill, "INV-1")

	due, err := adapters.NewReceivableScanRepository(pool, tx).ListCandidates(t.Context(), uuid.MustParse(tid.String()), date(t, "2027-01-01"), nil, 10)
	require.NoError(t, err)
	type named struct {
		kind string
		date time.Time
	}
	got := map[string]named{}
	for _, c := range due {
		got[c.OpeningReceivableID] = named{c.OpeningKind, c.BillDate}
	}
	require.Equal(t, map[string]named{gap: {"bill", date(t, "2026-04-10")}, diff: {"difference", date(t, "2026-04-10")}, numbered: {}}, got)
}
