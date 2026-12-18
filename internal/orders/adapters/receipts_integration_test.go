//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.
// arch-test:sql-contract — receipts, advance refunds and the receivable refresh's transfer out on real Postgres under
// RLS: every column round trips, writes are refused without the customer's money lock, the earmark reads.
// arch-test:raw-sql-justified — reads a receivable's columns as the schema owner (no repository reads applied_in or
// received), and the plan gate seeds 30,000 receipts in one statement as the schema owner (foreign keys off: the plan,
// not the order graph, is under test) and plans the SHIPPED statement text.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// underMoneyLock runs fn in a tenant transaction holding the customer's money lock, as every money writer does.
func (b moneyBooks) underMoneyLock(lead string, fn func(ctx context.Context) error) error {
	return b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := b.accounts().LockMoney(ctx, b.tid, lead); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// withoutMoneyLock runs fn in a tenant transaction that holds no money lock.
func (b moneyBooks) withoutMoneyLock(fn func(ctx context.Context) error) error {
	return b.tx.WithinTx(b.ctx, pg.TxScopeTenant, fn)
}

func (b moneyBooks) receipts() *adapters.ReceiptRepository {
	return adapters.NewReceiptRepository(b.pool, b.tx)
}

// newReceipt is a receipt of the customer of 10,000 by UPI, mutated before it is built.
func (b moneyBooks) newReceipt(lead string, mutate func(*receipt.NewInput)) *receipt.Receipt {
	b.t.Helper()
	in := receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: nextDocSeq(), CustomerLeadID: lead, AmountPaise: 10_000,
		Method: payment.MethodUPI, ReceivedOn: nowUTC(), By: b.actor, Now: nowUTC()}
	if mutate != nil {
		mutate(&in)
	}
	r, err := receipt.New(in)
	require.NoError(b.t, err)
	return r
}

// addReceipt stores the receipt under its customer's money lock.
func (b moneyBooks) addReceipt(r *receipt.Receipt) {
	b.t.Helper()
	require.NoError(b.t, b.underMoneyLock(r.CustomerLeadID(), func(ctx context.Context) error { return b.receipts().Add(ctx, r) }))
}

// updateReceipt runs mutate on the stored receipt under its customer's money lock and answers the receipt as mutated.
func (b moneyBooks) updateReceipt(r *receipt.Receipt, mutate func(*receipt.Receipt) error) *receipt.Receipt {
	b.t.Helper()
	var after *receipt.Receipt
	require.NoError(b.t, b.underMoneyLock(r.CustomerLeadID(), func(ctx context.Context) error {
		return b.receipts().UpdateByID(ctx, b.tid, r.ID(), func(x *receipt.Receipt) (bool, error) {
			after = x
			return true, mutate(x)
		})
	}))
	return after
}

// receiptSnapshot is every stored fact of a receipt, read through its getters.
func receiptSnapshot(r *receipt.Receipt) receipt.Snapshot {
	return receipt.Snapshot{ID: r.ID(), TenantID: r.TenantID(), NumberSeq: r.NumberSeq(), CustomerLeadID: r.CustomerLeadID(),
		AmountPaise: r.AmountPaise(), Method: r.Method(), FromOrderID: r.FromOrderID(), Reference: r.Reference(), ReceivedOn: r.ReceivedOn(),
		Notes: r.Notes(), OnAccountPaise: r.OnAccountPaise(), RefundedPaise: r.RefundedPaise(), OrderID: r.OrderID(), Earmark: r.Earmark(),
		EarmarkReason: r.EarmarkReason(), Version: r.Version(), CreatedAt: r.CreatedAt(), CreatedBy: r.CreatedBy(), CancelledAt: r.CancelledAt(),
		CancelReason: r.CancelReason(), CancelledBy: r.CancelledBy(), CancelRequest: cancelRequestOf(r)}
}

func cancelRequestOf(r *receipt.Receipt) *receipt.CancelRequest {
	if req, ok := r.CancelRequest(); ok {
		return &req
	}
	return nil
}

func (b moneyBooks) requireStoredReceipt(want *receipt.Receipt) {
	b.t.Helper()
	got, err := b.receipts().GetByID(b.ctx, b.tid, want.ID())
	require.NoError(b.t, err)
	require.Equal(b.t, receiptSnapshot(want), receiptSnapshot(got))
}

// receivableColumns are the stored columns of one receivable row (invoice or opening).
type receivableColumns struct{ received, appliedIn, appliedOut, outstanding int64 }

// receivableOf reads the receivable of the document (an invoice or an opening receivable) as the schema owner.
func (b moneyBooks) receivableOf(documentID string) receivableColumns {
	b.t.Helper()
	owner, err := pgx.Connect(b.ctx, sharedPG.OwnerDSN())
	require.NoError(b.t, err)
	defer func() { _ = owner.Close(context.WithoutCancel(b.ctx)) }()
	var c receivableColumns
	require.NoError(b.t, owner.QueryRow(b.ctx, `SELECT received_paise, applied_in_paise, applied_out_paise, outstanding_paise
		FROM orders.receivables WHERE tenant_id = $1 AND document_id = $2`, b.tid.String(), documentID).
		Scan(&c.received, &c.appliedIn, &c.appliedOut, &c.outstanding))
	return c
}

// Every column of a receipt round trips: a plain receipt with part applied at entry, its refunded amount moved under the
// row lock, a token held and then cancelled (its earmark released with its reason, the cancelled pair). Each write is
// refused without the customer's money lock, and outside a transaction. A reference the company has already is
// refused; a transfer's reference (the source order's number) may repeat. Each receipt is one receipt_recorded.
func TestReceiptRepo_RoundTripAndDuplicateReference(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	plain := b.newReceipt(lead, func(in *receipt.NewInput) { in.AppliedPaise, in.Reference, in.Notes = 4_000, "UTR-1", "advance" })

	require.ErrorIs(t, b.receipts().Add(b.ctx, plain), adapters.ErrNoTx)
	require.ErrorIs(t, b.withoutMoneyLock(func(ctx context.Context) error { return b.receipts().Add(ctx, plain) }), adapters.ErrMoneyLockNotHeld)
	b.addReceipt(plain)
	b.requireStoredReceipt(plain)

	require.ErrorIs(t, b.withoutMoneyLock(func(ctx context.Context) error {
		return b.receipts().UpdateByID(ctx, b.tid, plain.ID(), func(*receipt.Receipt) (bool, error) { return true, nil })
	}), adapters.ErrMoneyLockNotHeld)
	refunded := b.updateReceipt(plain, func(r *receipt.Receipt) error { return r.Refund(1_500, nowUTC()) })
	require.EqualValues(t, 1_500, refunded.RefundedPaise())
	require.EqualValues(t, 4_500, refunded.OnAccountPaise())
	b.requireStoredReceipt(refunded)

	token := b.newReceipt(lead, func(in *receipt.NewInput) { in.OrderID = o.ID().String() })
	b.addReceipt(token)
	b.requireStoredReceipt(token)
	held := b.updateReceipt(token, func(r *receipt.Receipt) error {
		require.True(t, r.HoldEarmark(nowUTC()))
		return nil
	})
	b.requireStoredReceipt(held)
	canceller := creditapplication.Author{MembershipID: membership.ID(uuid.NewString())}
	cancelled := b.updateReceipt(token, func(r *receipt.Receipt) error {
		return r.Cancel("entered twice", canceller, b.actor, receipt.ForOrder{}, nowUTC().Add(time.Hour))
	})
	require.Equal(t, receipt.EarmarkReleased, cancelled.Earmark())
	require.Equal(t, receipt.ReleaseReceiptCancelled, cancelled.EarmarkReason())
	require.Equal(t, canceller, cancelled.CancelledBy())
	b.requireStoredReceipt(cancelled)

	_, err := b.receipts().GetByID(b.ctx, b.tid, receipt.ID(uuid.NewString()))
	require.ErrorIs(t, err, receipt.ErrNotFound)
	_, err = b.receipts().GetByID(b.ctx, b.tid, "not-a-uuid")
	require.ErrorIs(t, err, receipt.ErrNotFound)

	dup := b.newReceipt(lead, func(in *receipt.NewInput) { in.Reference = "UTR-1" })
	require.ErrorIs(t, b.underMoneyLock(lead, func(ctx context.Context) error { return b.receipts().Add(ctx, dup) }), receipt.ErrDuplicateReference)
	for range 2 {
		tr, err := receipt.NewTransfer(receipt.TransferInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: nextDocSeq(),
			CustomerLeadID: lead, FromOrderID: o.ID().String(), OrderNumber: "SO-0001", AmountPaise: 2_000, ReceivedOn: nowUTC(), By: b.actor, Now: nowUTC()})
		require.NoError(t, err)
		b.addReceipt(tr)
		b.requireStoredReceipt(tr)
	}

	recorded := ordersOutboxOf[integrationevents.ReceiptRecordedV2](t, b.tid)
	require.Len(t, recorded, 4, "one receipt_recorded per receipt stored")
	require.Equal(t, plain.Number(), recorded[0].Number)
	require.Equal(t, b.actor.String(), recorded[0].RecordedByMembershipID)
	cancels := ordersOutboxOf[integrationevents.ReceiptCancelledV1](t, b.tid)
	require.Len(t, cancels, 1)
	require.Equal(t, o.ID().String(), cancels[0].OrderID)

	// a cancelled receipt frees its reference (one live receipt per reference): record it again; a repeat while it is live is refused
	first := b.newReceipt(lead, func(in *receipt.NewInput) { in.Reference = "UTR-2" })
	b.addReceipt(first)
	b.updateReceipt(first, func(r *receipt.Receipt) error {
		return r.Cancel("keyed twice", canceller, b.actor, receipt.ForOrder{}, nowUTC().Add(time.Hour))
	})
	again := b.newReceipt(lead, func(in *receipt.NewInput) { in.Reference = "UTR-2" })
	b.addReceipt(again)
	require.ErrorIs(t, b.underMoneyLock(lead, func(ctx context.Context) error {
		return b.receipts().Add(ctx, b.newReceipt(lead, func(in *receipt.NewInput) { in.Reference = "UTR-2" }))
	}), receipt.ErrDuplicateReference)
}

// The earmark reads walk idx_orders_receipts_order_earmarked: an order's receipts still earmarked are its one live token
// (pending or held), and the money it holds is its held token's (a token cancelled back to quotation, one the order
// refused as a second token, one released by the order's cancel, one its invoice applied, and another order's, are
// neither). Every receipt is written the way production writes it: recorded, taken or refused by its order, held,
// cancelled, released by the cancel's settlement or applied by the invoice's money step. Under a custom and a generic
// plan, beside a tail of 5,000 small companies, each read fixes the company and the order on that index alone: no Seq
// Scan, no Sort.
func TestReceiptRepo_EarmarkedReadsUseTheirIndex(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	earmarked := func(o *order.Order) ([]receipt.ID, int64) {
		t.Helper()
		ids, err := b.receipts().ListEarmarkedByOrder(b.ctx, b.tid, o.ID().String())
		require.NoError(t, err)
		held, err := b.receipts().GetHeldPaiseOfOrder(b.ctx, b.tid, o.ID().String())
		require.NoError(t, err)
		return ids, held
	}

	// o: a first token held, then cancelled back to quotation; a second taken and held; a third recorded beside the
	// second and refused by the order, which already took its token
	o, first := b.heldTokenOn(b.newOrder(lead))
	require.NoError(t, b.cancelReceipt(b.tx).Handle(b.ctx, command.CancelReceiptCommand{TenantID: b.tid, By: b.actor,
		Author: creditapplication.Author{MembershipID: b.actor}, ReceiptID: first, Reason: "entered twice", Order: receipt.OrderBackToQuotation}))
	require.NoError(t, b.applyReceiptCancel(b.tx).Handle(b.ctx, b.stepOf()))
	held, late := b.tokenReceipt(o, 3_000), b.tokenReceipt(o, 2_000)
	b.acceptToken(o, held)
	b.holdToken(o, held)
	b.acceptToken(o, late)
	refused := ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)
	require.Len(t, refused, 1, "the order refuses the second token")
	require.Equal(t, late.String(), refused[0].ReceiptID)
	require.NoError(t, command.NewReleaseEarmarkHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), time.Now).Handle(b.ctx, // as order_token_refused runs it
		command.ReleaseEarmarkCommand{TenantID: b.tid, OrderID: o.ID(), ReceiptID: late, Reason: receipt.ReleaseReason(refused[0].Reason)}))
	require.Equal(t, receipt.EarmarkReleased, b.receiptOf(first).Earmark())
	require.Equal(t, receipt.EarmarkReleased, b.receiptOf(late).Earmark())

	// waiting: a token not yet answered; other: another order's held token; cancelled: a held token the order's cancel
	// released; invoiced: a held token its invoice applied
	waiting := b.newOrder(lead)
	pending := b.tokenReceipt(waiting, 1_000)
	other := b.newOrder(lead)
	b.heldOn(other, 7_000)
	cancelled := b.newOrder(lead)
	released := b.heldOn(cancelled, 4_000)
	require.NoError(t, b.cancelOrder(b.tx, cancelled, order.MoneyKeepAsAdvance, nil))
	b.settle(b.cancelledStep(cancelled))
	require.Equal(t, receipt.ReleaseOrderCancelled, b.receiptOf(released).EarmarkReason())
	invoiced, _ := b.invoicedWithAppliedToken(5_000)

	ids, heldPaise := earmarked(o)
	require.Equal(t, []receipt.ID{held}, ids)
	require.EqualValues(t, 3_000, heldPaise)
	ids, heldPaise = earmarked(waiting)
	require.Equal(t, []receipt.ID{pending}, ids)
	require.Zero(t, heldPaise, "a pending token holds nothing yet")
	for name, gone := range map[string]*order.Order{"cancelled": cancelled, "invoiced": invoiced} {
		ids, heldPaise = earmarked(gone)
		require.Empty(t, ids, name)
		require.Zero(t, heldPaise, name)
	}

	const seed = "rer"
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.receipts", Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`,
		Args: []any{seed}}, tail.Rows("orders.receipts"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// receipt g of company g % 5: a third with no order; the rest each the one token of its own order (md5(seed || 'o' ||
	// g)), pending, held or released by the order's cancel by turns (an order holds at most one live token; an applied
	// token needs its invoice's application row and is proved in the repository part above)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on,
			on_account_paise, order_id, earmark, earmark_reason, created_at, created_by_membership_id)
		SELECT md5($1::text || 'r' || g)::uuid, md5($1::text || (g % 5))::uuid, g + 1, md5($1::text || 'c' || (g % 400))::uuid, 100, 'upi',
		       current_date - (g % 300), 100,
		       CASE WHEN g % 3 = 0 THEN NULL ELSE md5($1::text || 'o' || g)::uuid END,
		       CASE WHEN g % 3 = 0 THEN 'none' ELSE (ARRAY['pending', 'held', 'released'])[1 + (g / 3) % 3] END,
		       CASE WHEN g % 3 <> 0 AND (g / 3) % 3 = 2 THEN 'order_cancelled' ELSE '' END,
		       now() - (g || ' minutes')::interval, gen_random_uuid()
		FROM generate_series(0, 29999) g`, seed)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipts`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "orders.receipts") // and analysed

	tid := pgtest.Company(seed, 0)
	var orderID string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'o' || 5)::uuid::text`, seed).Scan(&orderID))
	for _, name := range []string{"ListEarmarkedReceiptIDsByOrder", "GetHeldPaiseOfOrder"} {
		st := pgtest.ShippedStatement(t, "sql/receipts.sql", name)
		for mode, plan := range st.PlanBoth(t, ordersPool(t), tid, st.Args(t, nil, map[string]any{"tenant_id": tid, "order_id": orderID})...) {
			what := name + " " + mode
			require.Equal(t, []string{"idx_orders_receipts_order_earmarked"}, pgtest.IndexNames(plan), "%s reads another index:\n%s", what, plan)
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				require.NotContains(t, []string{"Seq Scan", "Sort", "Incremental Sort"}, n.NodeType, "%s: %s of %s:\n%s", what, n.NodeType, n.Relation, plan)
				if n.IndexName != "" {
					require.Regexp(t, `\btenant_id = .*\border_id = `, n.IndexCond, "%s walks the index without fixing tenant_id and order_id:\n%s", what, plan)
				}
			})
		}
	}

	// the id-list read probes the primary key (tenant_id, id) once per id: no Seq Scan, no Sort beyond the id order of a handful
	byIDs := pgtest.ShippedStatement(t, "sql/receipts.sql", "GetReceiptsByIDs")
	probeIDs := []string{uuid.NewString(), uuid.NewString()}
	for mode, plan := range byIDs.PlanBoth(t, ordersPool(t), tid, byIDs.Args(t, nil, map[string]any{"tenant_id": tid, "ids": probeIDs})...) {
		what := "GetReceiptsByIDs " + mode
		require.Equal(t, []string{"receipts_pkey"}, pgtest.IndexNames(plan), "%s reads another index:\n%s", what, plan)
		pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
			require.NotEqual(t, "Seq Scan", n.NodeType, "%s: Seq Scan of %s:\n%s", what, n.Relation, plan)
			if n.IndexName != "" {
				require.Regexp(t, `\btenant_id = `, n.IndexCond, "%s walks the key without fixing tenant_id:\n%s", what, plan)
			}
		})
	}
}

// An advance refund and its reversal round trip (the domain's PaidOn is paid_on): the refund answers the reversal's id
// once it is reversed; a second reversal of it is ErrAlreadyReversed and writes nothing; the receipt's and the order's
// lists answer both, oldest first. Each write is refused without the customer's money lock. One event per row.
func TestAdvanceRefundRepo_RoundTrip(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	rc := b.newReceipt(lead, nil)
	b.addReceipt(rc)
	refunds := adapters.NewAdvanceRefundRepository(b.pool, b.tx)
	paidOn := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	f, err := advancerefund.New(advancerefund.NewInput{ID: advancerefund.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: nextDocSeq(),
		CustomerLeadID: lead, ReceiptID: rc.ID(), OrderID: o.ID().String(), AmountPaise: 4_000, Method: payment.MethodNEFT, Reference: "UTR-R1",
		Notes: "order cancelled", PaidOn: paidOn, Author: creditapplication.Author{MembershipID: b.actor}, Now: nowUTC()})
	require.NoError(t, err)

	require.ErrorIs(t, refunds.Add(b.ctx, f), adapters.ErrNoTx)
	require.ErrorIs(t, b.withoutMoneyLock(func(ctx context.Context) error { return refunds.Add(ctx, f) }), adapters.ErrMoneyLockNotHeld)
	require.NoError(t, b.underMoneyLock(lead, func(ctx context.Context) error { return refunds.Add(ctx, f) }))
	got, err := refunds.GetByID(b.ctx, b.tid, f.ID())
	require.NoError(t, err)
	require.Equal(t, advanceRefundSnapshot(f), advanceRefundSnapshot(got))
	require.Equal(t, paidOn, got.PaidOn())

	person := uuid.NewString()
	rev, err := advancerefund.NewReversal(got, "paid to the wrong account", creditapplication.Author{OperatorPersonID: person}, paidOn.AddDate(0, 0, 1),
		nowUTC().Add(time.Hour), advancerefund.ID(uuid.NewString()))
	require.NoError(t, err)
	require.NoError(t, b.underMoneyLock(lead, func(ctx context.Context) error { return refunds.Add(ctx, rev) }))
	gotRev, err := refunds.GetByID(b.ctx, b.tid, rev.ID())
	require.NoError(t, err)
	require.Equal(t, advanceRefundSnapshot(rev), advanceRefundSnapshot(gotRev))
	reversed, err := refunds.GetByID(b.ctx, b.tid, f.ID())
	require.NoError(t, err)
	require.Equal(t, rev.ID(), reversed.ReversedByID())

	again, err := advancerefund.NewReversal(got, "twice", creditapplication.Author{MembershipID: b.actor}, paidOn, nowUTC().Add(2*time.Hour),
		advancerefund.ID(uuid.NewString()))
	require.NoError(t, err, "a stale read lets the domain build it; the unique key refuses it")
	require.ErrorIs(t, b.underMoneyLock(lead, func(ctx context.Context) error { return refunds.Add(ctx, again) }), advancerefund.ErrAlreadyReversed)
	_, err = refunds.GetByID(b.ctx, b.tid, again.ID())
	require.ErrorIs(t, err, advancerefund.ErrNotFound)

	for name, list := range map[string]func() ([]*advancerefund.Refund, error){
		"by receipt": func() ([]*advancerefund.Refund, error) { return refunds.ListByReceipt(b.ctx, b.tid, rc.ID()) },
		"by order":   func() ([]*advancerefund.Refund, error) { return refunds.ListByOrder(b.ctx, b.tid, o.ID().String()) },
	} {
		rows, err := list()
		require.NoError(t, err, name)
		require.Len(t, rows, 2, name)
		require.Equal(t, []advancerefund.ID{f.ID(), rev.ID()}, []advancerefund.ID{rows[0].ID(), rows[1].ID()}, name)
		require.Equal(t, rev.ID(), rows[0].ReversedByID(), name)
	}

	refunded := ordersOutboxOf[integrationevents.AdvanceRefundedV1](t, b.tid)
	require.Len(t, refunded, 1)
	require.Equal(t, paidOn, refunded[0].RefundedOn)
	require.Equal(t, f.Number(), refunded[0].Number)
	reversals := ordersOutboxOf[integrationevents.AdvanceRefundReversedV1](t, b.tid)
	require.Len(t, reversals, 1)
	require.Equal(t, person, reversals[0].ReversedByOperatorPersonID)
}

// advanceRefundSnapshot is every stored fact of an advance refund or reversal, read through its getters.
func advanceRefundSnapshot(f *advancerefund.Refund) advancerefund.Snapshot {
	return advancerefund.Snapshot{ID: f.ID(), TenantID: f.TenantID(), NumberSeq: f.NumberSeq(), CustomerLeadID: f.CustomerLeadID(),
		ReceiptID: f.ReceiptID(), OrderID: f.OrderID(), AmountPaise: f.AmountPaise(), Method: f.Method(), Reference: f.Reference(), Notes: f.Notes(),
		PaidOn: f.PaidOn(), ReversesID: f.ReversesID(), Reason: f.Reason(), CreatedAt: f.CreatedAt(), Author: f.Author()}
}

// A caller without the customer's money lock is refused before it takes the receipt's row: while another transaction
// holds the row, the refusal comes at once instead of waiting for it, and the mutator never runs.
func TestReceiptRepo_UpdateRefusedWithoutMoneyLockBeforeTheRowLock(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	rc := b.newReceipt(lead, nil)
	b.addReceipt(rc)

	owner, err := pgx.Connect(b.ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(b.ctx)) })
	holder, err := owner.Begin(b.ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.WithoutCancel(b.ctx)) })
	_, err = holder.Exec(b.ctx, `SELECT 1 FROM orders.receipts WHERE id = $1 FOR UPDATE`, rc.ID().String())
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(b.ctx, 20*time.Second)
	defer cancel()
	ran := false
	start := time.Now()
	err = b.tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return b.receipts().UpdateByID(ctx, b.tid, rc.ID(), func(*receipt.Receipt) (bool, error) { ran = true; return false, nil })
	})
	require.ErrorIs(t, err, adapters.ErrMoneyLockNotHeld)
	require.False(t, ran)
	require.Less(t, time.Since(start), 10*time.Second, "the refusal waited for the row another transaction holds")
}

// AC3b item 3: the operator person who recorded a receipt inside the company's operator scope round trips; a member's
// receipt has none.
func TestReceiptRepo_TheOperatorWhoRecordedItRoundTrips(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	byStaff := b.newReceipt(lead, func(in *receipt.NewInput) { in.By, in.OperatorPersonID = "", uuid.NewString() })
	byMember := b.newReceipt(lead, nil)
	b.addReceipt(byStaff)
	b.addReceipt(byMember)
	b.requireStoredReceipt(byStaff)
	b.requireStoredReceipt(byMember)
	require.NotEmpty(t, byStaff.CreatedBy().OperatorPersonID)
	require.Empty(t, byStaff.CreatedBy().MembershipID, "support recorded it: no membership author")
	require.Empty(t, byMember.CreatedBy().OperatorPersonID)
}

// AC3b item 4: the receipts list names the order each receipt is earmarked to, in the one statement that reads the page
// (no read per row); a receipt for no order has no number.
func TestReceiptList_NamesTheOrderOfEachRow(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	token := b.newReceipt(lead, func(in *receipt.NewInput) { in.OrderID = o.ID().String() })
	plain := b.newReceipt(lead, nil)
	b.addReceipt(token)
	b.addReceipt(plain)
	scan, err := adapters.NewReceiptReader(b.pool, b.tx).ListReceiptsPage(b.ctx, b.tid, query.ReceiptFilter{}, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 51)
	require.NoError(t, err)
	rows := scan.Rows
	got := map[string]string{}
	for _, r := range rows {
		got[r.ID] = r.OrderNumber
	}
	require.Equal(t, map[string]string{token.ID().String(): documentnumber.Format(documentnumber.KindSalesOrder, o.NumberSeq()), plain.ID().String(): ""}, got)
}

// AC3b item 15: every status a list can filter by is read from the stored state of the receipt, so a receipt in each state
// answers to its own status and to no other (cancelled beats the rest; pending and held are a token's two states).
func TestReceiptList_EveryStatusMapsFromItsStoredState(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	pending := b.newReceipt(lead, func(in *receipt.NewInput) { in.OrderID = o.ID().String() })
	held := b.newReceipt(lead, func(in *receipt.NewInput) { in.OrderID = o.ID().String() })
	applied := b.newReceipt(lead, func(in *receipt.NewInput) { in.AppliedPaise = in.AmountPaise })
	unapplied := b.newReceipt(lead, nil)
	partly := b.newReceipt(lead, func(in *receipt.NewInput) { in.AppliedPaise = 4_000 })
	cancelled := b.newReceipt(lead, nil)
	for _, r := range []*receipt.Receipt{pending, held, applied, unapplied, partly, cancelled} {
		b.addReceipt(r)
	}
	b.updateReceipt(held, func(x *receipt.Receipt) error {
		require.True(t, x.HoldEarmark(nowUTC()))
		return nil
	})
	b.updateReceipt(cancelled, func(x *receipt.Receipt) error {
		return x.Cancel("entered twice", creditapplication.Author{MembershipID: b.actor}, b.actor, receipt.ForOrder{}, nowUTC())
	})
	reader := adapters.NewReceiptReader(b.pool, b.tx)
	for status, want := range map[string]*receipt.Receipt{"pending": pending, "held": held, "applied": applied, "unapplied": unapplied, "partly_applied": partly, "cancelled": cancelled} {
		scan, err := reader.ListReceiptsPage(b.ctx, b.tid, query.ReceiptFilter{Statuses: []string{status}}, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 51)
		require.NoError(t, err, status)
		rows := scan.Rows
		require.Len(t, rows, 1, status)
		require.Equal(t, want.ID().String(), rows[0].ID, status)
	}
}
