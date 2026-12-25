//go:build integration

// arch-test:no-timeout-needed — per-test clone database; seeding is a bounded loop of short txs.
// arch-test:sql-contract — the cheque register, its allocations and the receivables it feeds, on real Postgres under RLS.

package adapters_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// A cheque is promised money until it clears: in_cheques_paise shows it on the receivable while it
// is in hand or deposited, and only clearance writes the payment (and so lowers what is owed).
func TestCheque_AllocationShowsInChequesThenClearanceMovesItToReceived(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	cheques := adapters.NewChequeRepository(pool, tx)
	store := adapters.NewReceivableStore(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	payments := adapters.NewPaymentRepository(pool, tx)
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor)
	seedInvoiceGraph(t, tx, other, actor)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	require.NoError(t, err)
	o, err := adapters.NewOrderRepository(pool, tx).GetByID(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	lead := o.CustomerLeadID().String()
	total := inv.GrandTotalPaise()
	today := expiry.BusinessDay(time.Now(), 330) // the default company runs on IST

	newID := func() cheque.ID { return cheque.ID(uuid.NewString()) }
	record := command.NewRecordChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewOrderRepository(pool, tx), policy, time.Now, newID)
	deposit := command.NewDepositChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewDepositSlipRepository(pool, tx), policy, time.Now)
	newPayID := func() payment.ID { return payment.ID(uuid.NewString()) }
	clear := command.NewClearChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	bounce := command.NewBounceChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, adapters.NewOrderRepository(pool, tx), adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	represent := command.NewRepresentChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewOrderRepository(pool, tx), policy, time.Now)

	cmd := command.RecordChequeCommand{
		TenantID: tid, CustomerLeadID: lead, Number: "004521", DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos",
		AmountPaise: total, ChequeDate: today, Allocations: []command.AllocationInput{{OrderID: inv.OrderID().String(), AmountPaise: total}}, By: actor,
	}
	id, err := record.Handle(ctx, cmd)
	require.NoError(t, err)
	_, err = record.Handle(ctx, cmd)
	require.ErrorIs(t, err, cheque.ErrDuplicate, "the same bank and number is refused while the cheque is in play")
	dup := cmd
	dup.DraweeBank = "  hdfc   bank "
	_, err = record.Handle(ctx, dup)
	require.ErrorIs(t, err, cheque.ErrDuplicate, "the bank is compared without case or spacing")

	// what the allocation pays is named in one read: the order and its invoice (RCV-I16)
	refs, err := cheques.OrderRefs(ctx, tid, []string{inv.OrderID().String(), uuid.NewString()})
	require.NoError(t, err)
	require.Len(t, refs, 1, "an unknown order is absent")
	ref := refs[inv.OrderID().String()]
	require.Regexp(t, `^SO-\d{4,}$`, ref.OrderNumber)
	require.NotEmpty(t, ref.InvoiceNumber)

	r, err := store.Get(ctx, tid, invID.String())
	require.NoError(t, err)
	require.Equal(t, total, r.InChequesPaise, "a cheque in hand is promised money")
	require.Equal(t, total, r.OutstandingPaise, "and is not subtracted from what is owed")

	require.NoError(t, deposit.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id}))
	charge := int64(700)
	require.NoError(t, bounce.Handle(ctx, command.BounceChequeCommand{TenantID: tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, BankChargePaise: 500, CustomerChargePaise: &charge}))
	r, _ = store.Get(ctx, tid, invID.String())
	require.Zero(t, r.InChequesPaise, "a bounced cheque is no longer promised money")
	require.Equal(t, total+charge, r.OutstandingPaise, "the customer's bounce charge is owed on top of the bill")
	got, err := cheques.GetByID(ctx, tid, id)
	require.NoError(t, err)
	require.Len(t, got.Returns(), 1)
	require.EqualValues(t, 500, got.Returns()[0].BankChargePaise)
	require.Equal(t, inv.OrderID().String(), got.Returns()[0].ChargedOrderID, "the charge is fixed on the invoiced order at the bounce")

	// re-allocating the bounced cheque never drops or moves the charge (RCV-I3)
	setAlloc := command.NewSetChequeAllocationsHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, adapters.NewOrderRepository(pool, tx), adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	require.NoError(t, setAlloc.Handle(ctx, command.SetChequeAllocationsCommand{TenantID: tid, ChequeID: id, By: actor}))
	r, _ = store.Get(ctx, tid, invID.String())
	require.Equal(t, total+charge, r.OutstandingPaise, "the charge stays owed with no allocation left")
	require.NoError(t, setAlloc.Handle(ctx, command.SetChequeAllocationsCommand{TenantID: tid, ChequeID: id, By: actor,
		Allocations: []command.AllocationInput{{OrderID: inv.OrderID().String(), AmountPaise: total}}}))

	require.NoError(t, represent.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id}))
	r, _ = store.Get(ctx, tid, invID.String())
	require.Equal(t, total, r.InChequesPaise, "re-presented: promised again")
	require.NoError(t, deposit.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id}))
	require.NoError(t, clear.Handle(ctx, command.ClearChequeCommand{TenantID: tid, ChequeID: id, By: actor}))

	r, _ = store.Get(ctx, tid, invID.String())
	require.Zero(t, r.InChequesPaise)
	require.Equal(t, total, r.ReceivedPaise, "clearance wrote the payment")
	require.Equal(t, charge, r.OutstandingPaise, "the bill is paid; the bounce charge is still owed")

	// the company writes the charge off: the write-off settles what the bounce left owed (the merged
	// formula: billed − net − credited − written off + bounce charges)
	w, err := writeoff.New(writeoff.NewInput{
		ID: writeoff.ID(uuid.NewString()), TenantID: tid, OrderID: inv.OrderID().String(), InvoiceID: invID.String(), NumberSeq: 1,
		AmountPaise: charge, Reason: "bounce charge waived after payment", IssuedBy: actor, IssuedAt: time.Now().UTC(),
	})
	require.NoError(t, err)
	require.NoError(t, underOrderMoneyLock(t, tx, tid, w.OrderID(), func(ctx context.Context) error { return adapters.NewWriteOffRepository(pool, tx).Add(ctx, w) }))
	r, _ = store.Get(ctx, tid, invID.String())
	require.Equal(t, charge, r.WrittenOffPaise)
	require.Zero(t, r.OutstandingPaise, "nothing is owed once the charge is written off")
	paid, err := payments.ListByOrder(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	require.Len(t, paid, 1)
	require.Equal(t, payment.MethodCheque, paid[0].Method())
	require.Equal(t, id.String(), paid[0].ChequeID())

	// every persisted step wrote its event to the outbox, in the same transaction: recorded, deposited,
	// bounced, re-presented, deposited again, cleared (the allocation event is intra-module). The cleared line's paid event
	// comes first: the clearance writes its payments before the cheque row is persisted
	var published []string
	var bounced integrationevents.ChequeBouncedV1
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		var probe struct {
			ChequeID string `json:"cheque_id"`
		}
		require.NoError(t, json.Unmarshal(row.Message.Payload, &probe))
		if probe.ChequeID != id.String() {
			continue // another test's event on the shared relay
		}
		topic := row.Message.Metadata.Get(messaging.HeaderEventType)
		published = append(published, topic)
		if topic == integrationevents.TopicChequeBouncedV1 {
			require.NoError(t, json.Unmarshal(row.Message.Payload, &bounced))
		}
	}
	require.Equal(t, []string{
		integrationevents.TopicChequeRecordedV1, integrationevents.TopicChequeDepositedV1, integrationevents.TopicChequeBouncedV1,
		integrationevents.TopicChequeRepresentedV1, integrationevents.TopicChequeDepositedV1, integrationevents.TopicOrderPaidByChequeV1,
		integrationevents.TopicChequeClearedV1,
	}, published, "every persisted step wrote its event to the outbox, in order")
	require.True(t, bounced.S138Eligible, "the bounce event carries the Section 138 flag")
	require.Equal(t, 1, bounced.Presentation, "and the presentation that came back (it names the follow-ups)")
	require.Equal(t, lead, bounced.CustomerLeadID)

	otherCtx := tenancy.WithID(t.Context(), tenancy.ID(other.String()))
	_, err = cheques.GetByID(otherCtx, other, id)
	require.ErrorIs(t, err, cheque.ErrNotFound, "another company cannot read it")

	// the list reads: cleared view, keyset
	rows, err := cheques.ListCheques(ctx, tid, query.ChequeFilter{State: string(cheque.StateCleared)}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Len(t, rows[0].Allocations(), 1)
	rows, err = cheques.ListCheques(ctx, tid, query.ChequeFilter{State: string(cheque.StateInHand)}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, rows)
}

// A return memo that arrives after the cheque cleared takes the money back in the same transaction: the
// receivable owes it again; clearing the re-presented cheque a second time pays it again; the unique
// payment index (cheque, order, kind, presentation) lets both clearances and the reversal coexist.
func TestCheque_BounceAfterClearanceOwesTheMoneyAgain(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	cheques := adapters.NewChequeRepository(pool, tx)
	store := adapters.NewReceivableStore(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	payments := adapters.NewPaymentRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	require.NoError(t, err)
	orders := adapters.NewOrderRepository(pool, tx)
	o, err := orders.GetByID(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	total := inv.GrandTotalPaise()
	today := expiry.BusinessDay(time.Now(), 330)

	newPayID := func() payment.ID { return payment.ID(uuid.NewString()) }
	record := command.NewRecordChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, orders, policy, time.Now, func() cheque.ID { return cheque.ID(uuid.NewString()) })
	deposit := command.NewDepositChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewDepositSlipRepository(pool, tx), policy, time.Now)
	clear := command.NewClearChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	bounce := command.NewBounceChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, orders, adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	represent := command.NewRepresentChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewOrderRepository(pool, tx), policy, time.Now)

	id, err := record.Handle(ctx, command.RecordChequeCommand{
		TenantID: tid, CustomerLeadID: o.CustomerLeadID().String(), Number: "007001", DraweeBank: "ICICI Bank", DrawerName: "Verma Pharma",
		AmountPaise: total, ChequeDate: today, Allocations: []command.AllocationInput{{OrderID: inv.OrderID().String(), AmountPaise: total}}, By: actor,
	})
	require.NoError(t, err)
	require.NoError(t, deposit.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id}))
	require.NoError(t, clear.Handle(ctx, command.ClearChequeCommand{TenantID: tid, ChequeID: id, By: actor}))
	r, err := store.Get(ctx, tid, invID.String())
	require.NoError(t, err)
	require.Zero(t, r.OutstandingPaise, "cleared: paid")

	require.NoError(t, bounce.Handle(ctx, command.BounceChequeCommand{TenantID: tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, By: actor}))
	r, _ = store.Get(ctx, tid, invID.String())
	require.Equal(t, total, r.OutstandingPaise, "the late return memo took the money back: owed again")
	require.Zero(t, r.ReceivedPaise)
	paid, err := payments.ListByOrder(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	require.Len(t, paid, 2)

	require.NoError(t, represent.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id}))
	require.NoError(t, deposit.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id}))
	require.NoError(t, clear.Handle(ctx, command.ClearChequeCommand{TenantID: tid, ChequeID: id, By: actor}))
	r, _ = store.Get(ctx, tid, invID.String())
	require.Zero(t, r.OutstandingPaise, "cleared a second time: paid again")
	paid, _ = payments.ListByOrder(ctx, tid, inv.OrderID())
	require.Len(t, paid, 3)

	var afterClearance bool
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != integrationevents.TopicChequeBouncedV1 {
			continue
		}
		var ev integrationevents.ChequeBouncedV1
		require.NoError(t, json.Unmarshal(row.Message.Payload, &ev))
		if ev.ChequeID == id.String() {
			afterClearance = ev.AfterClearance
			require.Equal(t, actor.String(), ev.RecordedByMembershipID)
		}
	}
	require.True(t, afterClearance, "the event says the cheque had cleared")
}

// The unallocated rest of a cleared cheque goes to another order of the customer, and its payment is
// written in the same transaction as the allocation (RCV-I1), on the presentation that cleared.
func TestCheque_ClearedRestIsAllocatedAndPaid(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	cheques := adapters.NewChequeRepository(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	payments := adapters.NewPaymentRepository(pool, tx)
	orders := adapters.NewOrderRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	require.NoError(t, err)
	first, err := orders.GetByID(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	second, err := order.New(order.NewInput{NumberSeq: nextDocSeq(), ID: order.ID(uuid.NewString()), TenantID: tid,
		ApprovedQuotationID: quotation.ID(uuid.NewString()), CustomerLeadID: quotation.CustomerLeadID(first.CustomerLeadID().String()),
		ConfirmedItems: []quotation.LineItem{sampleLineItem()}, CreatedByMembershipID: actor, Now: nowUTC(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, orders.Add(ctx, second))
	today := expiry.BusinessDay(time.Now(), 330)
	newPayID := func() payment.ID { return payment.ID(uuid.NewString()) }

	id, err := command.NewRecordChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, orders, policy, time.Now, func() cheque.ID { return cheque.ID(uuid.NewString()) }).Handle(ctx, command.RecordChequeCommand{
		TenantID: tid, CustomerLeadID: first.CustomerLeadID().String(), Number: "007101", DraweeBank: "Axis Bank", DrawerName: "Verma Pharma",
		AmountPaise: inv.GrandTotalPaise() + 25000, ChequeDate: today,
		Allocations: []command.AllocationInput{{OrderID: first.ID().String(), AmountPaise: inv.GrandTotalPaise()}}, By: actor,
	})
	require.NoError(t, err)
	require.NoError(t, command.NewDepositChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewDepositSlipRepository(pool, tx), policy, time.Now).Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id}))
	require.NoError(t, command.NewClearChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID).Handle(ctx, command.ClearChequeCommand{TenantID: tid, ChequeID: id, By: actor}))

	set := command.NewSetChequeAllocationsHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, orders, adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	require.NoError(t, set.Handle(ctx, command.SetChequeAllocationsCommand{TenantID: tid, ChequeID: id, By: actor, Allocations: []command.AllocationInput{
		{OrderID: first.ID().String(), AmountPaise: inv.GrandTotalPaise()}, {OrderID: second.ID().String(), AmountPaise: 25000},
	}}))
	paid, err := payments.ListByOrder(ctx, tid, second.ID())
	require.NoError(t, err)
	require.Len(t, paid, 1, "the rest's payment is written with the allocation")
	require.EqualValues(t, 25000, paid[0].AmountPaise())
	require.Equal(t, payment.KindFull, paid[0].Kind(), "a cleared line is a full payment")
	got, err := orders.GetByID(ctx, tid, second.ID())
	require.NoError(t, err)
	require.Equal(t, order.StateQuotationApproved, got.State(), "the money write moves no order: the order takes its token by event")
	require.Contains(t, paidByChequeEvents(t, pool, id.String()), paid[0].ID().String(), "the line's paid event is in the outbox with it")
	c, err := cheques.GetByID(ctx, tid, id)
	require.NoError(t, err)
	require.Zero(t, c.UnallocatedPaise())
	require.ErrorIs(t, set.Handle(ctx, command.SetChequeAllocationsCommand{TenantID: tid, ChequeID: id, By: actor, Allocations: []command.AllocationInput{
		{OrderID: second.ID().String(), AmountPaise: 25000},
	}}), cheque.ErrClearedLineFixed, "a cleared line cannot be dropped")
}

// A series of PDCs is one transaction: a number already in play refuses the whole series and logs none
// of it (RCV-I14).
func TestChequeSeries_ADuplicateRefusesTheWholeSeries(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	cheques := adapters.NewChequeRepository(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	today := expiry.BusinessDay(time.Now(), 330)
	lead := uuid.NewString()
	series := command.NewRecordChequeSeriesHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewOrderRepository(pool, tx), policy, time.Now, func() cheque.ID { return cheque.ID(uuid.NewString()) })
	cmd := func(numbers ...string) command.RecordChequeSeriesCommand {
		c := command.RecordChequeSeriesCommand{TenantID: tid, CustomerLeadID: lead, DraweeBank: "SBI", DrawerName: "Gupta Pharma", By: actor}
		for i, n := range numbers {
			c.Cheques = append(c.Cheques, command.SeriesCheque{Number: n, ChequeDate: today.AddDate(0, i, 0), AmountPaise: 30000})
		}
		return c
	}
	res, err := series.Handle(ctx, cmd("400001", "400002"))
	require.NoError(t, err)
	require.Len(t, res.ChequeIDs, 2)
	_, err = series.Handle(ctx, cmd("400003", "400004", "400002"))
	require.ErrorIs(t, err, cheque.ErrDuplicate)
	rows, err := cheques.ListCheques(ctx, tid, query.ChequeFilter{State: string(cheque.StateInHand)}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 2, "nothing of the refused series was logged")
}

// A history list (here: handed back) reads newest cheque date first, keyset descending (RCV-M7).
func TestCheque_HistoryListsAreNewestFirst(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	cheques := adapters.NewChequeRepository(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	today := expiry.BusinessDay(time.Now(), 330)
	record := command.NewRecordChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewOrderRepository(pool, tx), policy, time.Now, func() cheque.ID { return cheque.ID(uuid.NewString()) })
	handBack := command.NewReturnChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewDepositSlipRepository(pool, tx), policy, time.Now)
	var ids []cheque.ID
	for i, n := range []string{"500001", "500002", "500003"} {
		id, err := record.Handle(ctx, command.RecordChequeCommand{
			TenantID: tid, CustomerLeadID: uuid.NewString(), Number: n, DraweeBank: "SBI", DrawerName: "X", AmountPaise: 100,
			ChequeDate: today.AddDate(0, 0, -i), ReceivedOn: today.AddDate(0, 0, -5), By: actor,
		})
		require.NoError(t, err)
		require.NoError(t, handBack.Handle(ctx, command.ReturnChequeCommand{TenantID: tid, ChequeID: id, Reason: "paid by UPI"}))
		ids = append(ids, id)
	}
	f := query.ChequeFilter{State: string(cheque.StateReturned), Sort: listquery.Sort{Key: query.ChequeSortDate, Dir: listquery.Desc}}
	first, err := cheques.ListCheques(ctx, tid, f, pagination.Cursor{}, 2)
	require.NoError(t, err)
	require.Len(t, first, 2)
	require.Equal(t, ids[0], first[0].ID(), "the latest date first")
	require.Equal(t, ids[1], first[1].ID())
	next, err := cheques.ListCheques(ctx, tid, f, pagination.Cursor{SortValue: first[1].ChequeDate(), ID: first[1].ID().String()}, 2)
	require.NoError(t, err)
	require.Len(t, next, 1)
	require.Equal(t, ids[2], next[0].ID(), "the keyset walks back")
}

// A handed-back cheque frees its (bank, number); a cheque dated in the future cannot be deposited.
func TestCheque_ReturnedFreesTheNumber_PostDatedIsNotDue(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	cheques := adapters.NewChequeRepository(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	today := expiry.BusinessDay(time.Now(), 330)
	newID := func() cheque.ID { return cheque.ID(uuid.NewString()) }
	record := command.NewRecordChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewOrderRepository(pool, tx), policy, time.Now, newID)
	cmd := command.RecordChequeCommand{
		TenantID: tid, CustomerLeadID: uuid.NewString(), Number: "009999", DraweeBank: "SBI", DrawerName: "Gupta Pharma",
		AmountPaise: 5000, ChequeDate: today.AddDate(0, 0, 20), By: actor,
	}
	id, err := record.Handle(ctx, cmd)
	require.NoError(t, err)
	slips := adapters.NewDepositSlipRepository(pool, tx)
	require.ErrorIs(t, command.NewDepositChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, slips, policy, time.Now).Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id}), cheque.ErrNotDue)

	require.NoError(t, command.NewReturnChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, slips, policy, time.Now).Handle(ctx, command.ReturnChequeCommand{TenantID: tid, ChequeID: id, Reason: "customer paid by UPI"}))
	_, err = record.Handle(ctx, cmd)
	require.NoError(t, err, "the number is free again once the cheque was handed back")
}

// paidByChequeEvents is the payment ids of the orders.order_paid_by_cheque.v1 events of cheque chequeID in the outbox.
func paidByChequeEvents(t *testing.T, pool *pgxpool.Pool, chequeID string) []string {
	t.Helper()
	var out []string
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != integrationevents.TopicOrderPaidByChequeV1 {
			continue
		}
		var ev integrationevents.OrderPaidByChequeV1
		require.NoError(t, json.Unmarshal(row.Message.Payload, &ev))
		if ev.ChequeID == chequeID {
			out = append(out, ev.PaymentID)
		}
	}
	return out
}

// The order takes a cleared cheque line as its token in its own transaction, on real Postgres: the ref is stored in
// token_payment_id (a foreign key to the payment) and read back; a bounce handled before the take leaves the order
// waiting, because the take reads the cheque_return under the order's lock (F5).
func TestChequeToken_TheOrderTakesTheClearedLineByItsRef(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	cheques := adapters.NewChequeRepository(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	payments := adapters.NewPaymentRepository(pool, tx)
	orders := adapters.NewOrderRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	require.NoError(t, err)
	invoiced, err := orders.GetByID(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	lead := invoiced.CustomerLeadID().String()
	waiting := func() order.ID {
		o, err := order.New(order.NewInput{NumberSeq: nextDocSeq(), ID: order.ID(uuid.NewString()), TenantID: tid,
			ApprovedQuotationID: quotation.ID(uuid.NewString()), CustomerLeadID: quotation.CustomerLeadID(lead),
			ConfirmedItems: []quotation.LineItem{sampleLineItem()}, CreatedByMembershipID: actor, Now: nowUTC(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
		require.NoError(t, err)
		require.NoError(t, orders.Add(ctx, o))
		return o.ID()
	}
	today := expiry.BusinessDay(time.Now(), 330)
	newPayID := func() payment.ID { return payment.ID(uuid.NewString()) }
	record := command.NewRecordChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, orders, policy, time.Now, func() cheque.ID { return cheque.ID(uuid.NewString()) })
	deposit := command.NewDepositChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewDepositSlipRepository(pool, tx), policy, time.Now)
	clear := command.NewClearChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	bounce := command.NewBounceChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, orders, adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	take := command.NewTakeChequeTokenHandler(tx, orders, payments, time.Now)
	giveBack := command.NewReturnChequeTokenHandler(tx, orders, payments, time.Now)
	cleared := func(number string, oid order.ID) (cheque.ID, payment.ID) {
		id, err := record.Handle(ctx, command.RecordChequeCommand{
			TenantID: tid, CustomerLeadID: lead, Number: number, DraweeBank: "HDFC Bank", DrawerName: "Verma Pharma",
			AmountPaise: 25000, ChequeDate: today, Allocations: []command.AllocationInput{{OrderID: oid.String(), AmountPaise: 25000}}, By: actor,
		})
		require.NoError(t, err)
		require.NoError(t, deposit.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id}))
		require.NoError(t, clear.Handle(ctx, command.ClearChequeCommand{TenantID: tid, ChequeID: id, By: actor}))
		paid := paidByChequeEvents(t, pool, id.String())
		require.Len(t, paid, 1, "one paid event per line, committed with the payment")
		return id, payment.ID(paid[0])
	}
	takeCmd := func(oid order.ID, id cheque.ID, pid payment.ID) command.TakeChequeTokenCommand {
		return command.TakeChequeTokenCommand{TenantID: tid, OrderID: oid, PaymentID: pid, ChequeID: id.String(), Presentation: 1, By: actor}
	}

	first := waiting()
	chq, pid := cleared("008001", first)
	o, err := orders.GetByID(ctx, tid, first)
	require.NoError(t, err)
	require.Equal(t, order.StateQuotationApproved, o.State(), "the clearance moves no order")
	require.NoError(t, take.Handle(ctx, takeCmd(first, chq, pid)))
	require.NoError(t, take.Handle(ctx, takeCmd(first, chq, pid)), "a redelivery")
	o, err = orders.GetByID(ctx, tid, first)
	require.NoError(t, err)
	require.Equal(t, order.StateTokenPaid, o.State())
	ref, has := o.TokenRef()
	require.True(t, has)
	require.Equal(t, order.TokenRef{Kind: order.TokenChequePayment, ID: pid.String()}, ref, "the ref is stored and read back")

	require.NoError(t, bounce.Handle(ctx, command.BounceChequeCommand{TenantID: tid, ChequeID: chq, Reason: cheque.ReasonInsufficientFunds, By: actor}))
	require.NoError(t, giveBack.Handle(ctx, command.ReturnChequeTokenCommand{TenantID: tid, OrderID: first, PaymentID: pid, By: actor}))
	o, err = orders.GetByID(ctx, tid, first)
	require.NoError(t, err)
	require.Equal(t, order.StateQuotationApproved, o.State())
	_, has = o.TokenRef()
	require.False(t, has, "the ref is cleared with the token")

	// the bounce is handled before the take: the return finds no ref, the take finds the cheque_return
	second := waiting()
	chq2, pid2 := cleared("008002", second)
	require.NoError(t, bounce.Handle(ctx, command.BounceChequeCommand{TenantID: tid, ChequeID: chq2, Reason: cheque.ReasonInsufficientFunds, By: actor}))
	require.NoError(t, giveBack.Handle(ctx, command.ReturnChequeTokenCommand{TenantID: tid, OrderID: second, PaymentID: pid2, By: actor}))
	require.NoError(t, take.Handle(ctx, takeCmd(second, chq2, pid2)))
	o, err = orders.GetByID(ctx, tid, second)
	require.NoError(t, err)
	require.Equal(t, order.StateQuotationApproved, o.State(), "a returned cheque never pays the token")
}

// On real Postgres: the token cheque bounces while another cleared cheque of the order is live, so the token moves to
// it (token_payment_id is rewritten, orders.order_token_moved.v1 is in the outbox) and the order stays token_paid.
func TestChequeToken_AnotherLivePaymentKeepsTheToken(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	cheques := adapters.NewChequeRepository(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	payments := adapters.NewPaymentRepository(pool, tx)
	orders := adapters.NewOrderRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	require.NoError(t, err)
	invoiced, err := orders.GetByID(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	lead := invoiced.CustomerLeadID().String()
	o, err := order.New(order.NewInput{NumberSeq: nextDocSeq(), ID: order.ID(uuid.NewString()), TenantID: tid,
		ApprovedQuotationID: quotation.ID(uuid.NewString()), CustomerLeadID: quotation.CustomerLeadID(lead),
		ConfirmedItems: []quotation.LineItem{sampleLineItem()}, CreatedByMembershipID: actor, Now: nowUTC(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, orders.Add(ctx, o))
	oid := o.ID()

	today := expiry.BusinessDay(time.Now(), 330)
	newPayID := func() payment.ID { return payment.ID(uuid.NewString()) }
	record := command.NewRecordChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, orders, policy, time.Now, func() cheque.ID { return cheque.ID(uuid.NewString()) })
	deposit := command.NewDepositChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewDepositSlipRepository(pool, tx), policy, time.Now)
	clear := command.NewClearChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	bounce := command.NewBounceChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, payments, orders, adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	take := command.NewTakeChequeTokenHandler(tx, orders, payments, time.Now)
	giveBack := command.NewReturnChequeTokenHandler(tx, orders, payments, time.Now)
	cleared := func(number string) (cheque.ID, payment.ID) {
		id, err := record.Handle(ctx, command.RecordChequeCommand{
			TenantID: tid, CustomerLeadID: lead, Number: number, DraweeBank: "HDFC Bank", DrawerName: "Verma Pharma",
			AmountPaise: 25000, ChequeDate: today, Allocations: []command.AllocationInput{{OrderID: oid.String(), AmountPaise: 25000}}, By: actor,
		})
		require.NoError(t, err)
		require.NoError(t, deposit.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id}))
		require.NoError(t, clear.Handle(ctx, command.ClearChequeCommand{TenantID: tid, ChequeID: id, By: actor}))
		paid := paidByChequeEvents(t, pool, id.String())
		require.Len(t, paid, 1)
		pid := payment.ID(paid[0])
		require.NoError(t, take.Handle(ctx, command.TakeChequeTokenCommand{TenantID: tid, OrderID: oid, PaymentID: pid, ChequeID: id.String(), Presentation: 1, By: actor}))
		return id, pid
	}
	tokenCheque, tokenPay := cleared("008101")
	_, otherPay := cleared("008102")

	require.NoError(t, bounce.Handle(ctx, command.BounceChequeCommand{TenantID: tid, ChequeID: tokenCheque, Reason: cheque.ReasonInsufficientFunds, By: actor}))
	require.NoError(t, giveBack.Handle(ctx, command.ReturnChequeTokenCommand{TenantID: tid, OrderID: oid, PaymentID: tokenPay, By: actor}))
	got, err := orders.GetByID(ctx, tid, oid)
	require.NoError(t, err)
	require.Equal(t, order.StateTokenPaid, got.State(), "the other live cheque money keeps the token")
	ref, has := got.TokenRef()
	require.True(t, has)
	require.Equal(t, order.TokenRef{Kind: order.TokenChequePayment, ID: otherPay.String()}, ref, "token_payment_id now names it")

	var moved []integrationevents.OrderTokenMovedV1
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != integrationevents.TopicOrderTokenMovedV1 {
			continue
		}
		var ev integrationevents.OrderTokenMovedV1
		require.NoError(t, json.Unmarshal(row.Message.Payload, &ev))
		if ev.OrderID == oid.String() {
			moved = append(moved, ev)
		}
	}
	require.Len(t, moved, 1, "one event for the move")
	require.Equal(t, tokenPay.String(), moved[0].PriorTokenID)
	require.Equal(t, otherPay.String(), moved[0].TokenID)
	require.Equal(t, string(order.TokenChequePayment), moved[0].TokenKind)
}

// The register's filters (bank and number prefix, inclusive amount and date bounds) and its two sorts.
func TestChequeRepository_ListFiltersAndSorts(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	cheques := adapters.NewChequeRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tid)
	today := expiry.BusinessDay(time.Now(), 330)
	record := command.NewRecordChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewOrderRepository(pool, tx),
		adapters.NewPolicyReplicaRepository(pool, tx), time.Now, func() cheque.ID { return cheque.ID(uuid.NewString()) })
	add := func(number, bank string, amount int64, ago int) cheque.ID {
		t.Helper()
		id, err := record.Handle(ctx, command.RecordChequeCommand{
			TenantID: tid, CustomerLeadID: uuid.NewString(), Number: number, DraweeBank: bank, DrawerName: "X", AmountPaise: amount,
			ChequeDate: today.AddDate(0, 0, -ago), ReceivedOn: today.AddDate(0, 0, -ago), By: memberid.ID(uuid.NewString()),
		})
		require.NoError(t, err)
		return id
	}
	old := add("000321", "HDFC Bank", 300000, 20)
	mid := add("000399", "State Bank of India", 100000, 10)
	young := add("004521", "HDFC Bank", 200000, 1)

	from, to := today.AddDate(0, 0, -12), today.AddDate(0, 0, -5)
	low, high := int64(200000), int64(199999)
	for name, c := range map[string]struct {
		f    query.ChequeFilter
		want []cheque.ID
	}{
		"date asc":    {query.ChequeFilter{}, []cheque.ID{old, mid, young}},
		"date desc":   {query.ChequeFilter{Sort: listquery.Sort{Key: query.ChequeSortDate, Dir: listquery.Desc}}, []cheque.ID{young, mid, old}},
		"amount desc": {query.ChequeFilter{Sort: listquery.Sort{Key: query.ChequeSortAmount, Dir: listquery.Desc}}, []cheque.ID{old, young, mid}},
		"bank":        {query.ChequeFilter{BankPrefix: "hdfc"}, []cheque.ID{old, young}},
		"number":      {query.ChequeFilter{NumberPrefix: "0003"}, []cheque.ID{old, mid}},
		"amount min":  {query.ChequeFilter{AmountMin: &low}, []cheque.ID{old, young}},
		"amount max":  {query.ChequeFilter{AmountMax: &high}, []cheque.ID{mid}},
		"dates":       {query.ChequeFilter{DatedAfter: &from, DueBy: &to}, []cheque.ID{mid}},
	} {
		got, err := cheques.ListCheques(ctx, tid, c.f, pagination.Cursor{}, 10)
		require.NoError(t, err, name)
		ids := []cheque.ID{}
		for _, ch := range got {
			ids = append(ids, ch.ID())
		}
		require.Equal(t, c.want, ids, name)
	}
}
