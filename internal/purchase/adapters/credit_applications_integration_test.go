//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — credit applications (append-only, one reversal per application) and the stored credit of
// payments, debit notes and opening payables, with their events in the outbox, on real Postgres under RLS; applying
// credit in one locked transaction (a second money writer of one supplier queues on its money lock; a refused line
// writes nothing).
// arch-test:raw-sql-reason — the plan gate seeds thousands of applications in one statement as the schema owner
// (foreign keys off: the plan, not the document graph, is under test) and plans the SHIPPED statement text; a
// refused payment is proved unwritten by counting its rows directly.

package adapters_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// creditNow is a write's clock at the precision Postgres keeps (microseconds), so a round trip compares equal.
func creditNow() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

func newApplicationID() creditapplication.ID { return creditapplication.ID(ids.NewV7().String()) }

// applyFrom builds the applications of one payment of b's supplier to targets of the given kinds, 1_000 paise
// more each line.
func (b openingBooks) applyFrom(source string, kinds ...creditapplication.TargetKind) *creditapplication.Batch {
	b.t.Helper()
	lines := make([]creditapplication.Line, 0, len(kinds))
	for i, k := range kinds {
		lines = append(lines, creditapplication.Line{TargetKind: k, TargetID: ids.NewV7().String(), AmountPaise: int64(1_000 * (i + 1))})
	}
	batch, err := creditapplication.NewBatch(creditapplication.NewInput{TenantID: b.tid, PartyID: b.supplier.String(),
		SourceKind: creditapplication.SourcePayment, SourceID: source, AppliedOn: time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		Lines: lines, Author: creditapplication.Author{MembershipID: b.actor}, Now: creditNow(), NewID: newApplicationID})
	require.NoError(b.t, err)
	return batch
}

// requireSameEntry holds every field of a read entry against the one written.
func requireSameEntry(t *testing.T, want, got *creditapplication.Application) {
	t.Helper()
	require.Equal(t, want.ID(), got.ID())
	require.Equal(t, want.TenantID(), got.TenantID())
	require.Equal(t, want.PartyID(), got.PartyID())
	require.Equal(t, want.SourceKind(), got.SourceKind())
	require.Equal(t, want.SourceID(), got.SourceID())
	require.Equal(t, want.TargetKind(), got.TargetKind())
	require.Equal(t, want.TargetID(), got.TargetID())
	require.Equal(t, want.AmountPaise(), got.AmountPaise())
	require.Equal(t, want.ReversesID(), got.ReversesID())
	require.Equal(t, want.Reason(), got.Reason())
	require.True(t, want.AppliedOn().Equal(got.AppliedOn()), "applied_on %s, read %s", want.AppliedOn(), got.AppliedOn())
	require.True(t, want.CreatedAt().Equal(got.CreatedAt()), "created_at %s, read %s", want.CreatedAt(), got.CreatedAt())
	require.Equal(t, want.Author(), got.Author())
}

func liveIDs(t *testing.T, apps []*creditapplication.Application) []creditapplication.ID {
	t.Helper()
	out := []creditapplication.ID{}
	for _, a := range apps {
		out = append(out, a.ID())
	}
	return out
}

// An application is read back whole; it stands until its reversal is written, which names it, and the source's
// live list then leaves it out.
func TestCreditApplicationRepo_AddReadAndLive(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	repo := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx)
	source := ids.NewV7().String()
	batch := b.applyFrom(source, creditapplication.TargetBill, creditapplication.TargetOpening)
	written := batch.Applications()
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return repo.Add(ctx, batch) }))

	for _, w := range written {
		got, err := repo.GetByID(ctx, b.tid, w.ID())
		require.NoError(t, err)
		requireSameEntry(t, w, got)
		require.Empty(t, got.ReversedByID())
	}
	live, err := repo.ListLiveBySource(ctx, b.tid, source)
	require.NoError(t, err)
	require.Equal(t, []creditapplication.ID{written[0].ID(), written[1].ID()}, liveIDs(t, live))

	first, err := repo.GetByID(ctx, b.tid, written[0].ID())
	require.NoError(t, err)
	// LeadKart staff undo it inside the company's operator scope: the reversal names the operator's person
	operator := creditapplication.Author{OperatorPersonID: ids.NewV7().String()}
	reversal, err := creditapplication.NewReversal(first, "applied to the wrong bill", operator, creditDay, creditNow(), newApplicationID())
	require.NoError(t, err)
	rev := reversal.Applications()[0]
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return repo.Add(ctx, reversal) }))

	live, err = repo.ListLiveBySource(ctx, b.tid, source)
	require.NoError(t, err)
	require.Equal(t, []creditapplication.ID{written[1].ID()}, liveIDs(t, live), "a reversed application and its reversal are not live")
	first, err = repo.GetByID(ctx, b.tid, written[0].ID())
	require.NoError(t, err)
	require.Equal(t, rev.ID(), first.ReversedByID())
	gotRev, err := repo.GetByID(ctx, b.tid, rev.ID())
	require.NoError(t, err)
	requireSameEntry(t, rev, gotRev)
	require.Equal(t, written[0].ID(), gotRev.ReversesID())
	require.Empty(t, gotRev.ReversedByID())

	_, err = repo.GetByID(ctx, b.tid, newApplicationID())
	require.ErrorIs(t, err, creditapplication.ErrNotFound)
	_, err = repo.GetByID(ctx, tenant.ID(ids.NewV7().String()), written[1].ID())
	require.ErrorIs(t, err, creditapplication.ErrNotFound, "another company never reads it")
	other, err := repo.ListLiveBySource(ctx, tenant.ID(ids.NewV7().String()), source)
	require.NoError(t, err)
	require.Empty(t, other)
}

// Two reversals of one application, both built while it stood: the unique key turns the second into
// ErrAlreadyReversed, and nothing of it is written (no row, no event).
func TestCreditApplicationRepo_SecondReversalIsAlreadyReversed(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	repo := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx)
	batch := b.applyFrom(ids.NewV7().String(), creditapplication.TargetBill)
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return repo.Add(ctx, batch) }))
	app, err := repo.GetByID(ctx, b.tid, batch.Applications()[0].ID())
	require.NoError(t, err)

	reverse := func() *creditapplication.Batch {
		r, rerr := creditapplication.NewReversal(app, "keyed twice", creditapplication.Author{MembershipID: b.actor}, creditDay, creditNow(), newApplicationID())
		require.NoError(t, rerr)
		return r
	}
	first, second := reverse(), reverse()
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return repo.Add(ctx, first) }))
	secondID := second.Applications()[0].ID()
	require.ErrorIs(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return repo.Add(ctx, second) }), creditapplication.ErrAlreadyReversed)

	_, err = repo.GetByID(ctx, b.tid, secondID)
	require.ErrorIs(t, err, creditapplication.ErrNotFound, "the refused reversal wrote nothing")
	got, err := repo.GetByID(ctx, b.tid, app.ID())
	require.NoError(t, err)
	require.Equal(t, first.Applications()[0].ID(), got.ReversedByID())
	require.Len(t, creditEventsOf[integrationevents.CreditApplicationReversedV1](t, b.tid), 1)
}

// One write of three applications is one purchase.credit_applied.v1, its items in the order the write named them.
func TestCreditApplicationRepo_AddDrainsOneOutboxRow(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	repo := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx)
	source := ids.NewV7().String()
	batch := b.applyFrom(source, creditapplication.TargetBill, creditapplication.TargetOpening, creditapplication.TargetBill)
	written := batch.Applications()
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return repo.Add(ctx, batch) }))

	got := creditEventsOf[integrationevents.CreditAppliedV1](t, b.tid)
	require.Len(t, got, 1)
	ev := got[0]
	require.Equal(t, b.supplier.String(), ev.SupplierID.String())
	require.Equal(t, "payment", ev.SourceKind)
	require.Equal(t, source, ev.SourceID.String())
	require.Len(t, ev.Items, 3)
	for i, w := range written {
		require.Equal(t, w.ID().String(), ev.Items[i].ApplicationID.String())
		require.Equal(t, string(w.TargetKind()), ev.Items[i].TargetKind)
		require.Equal(t, w.TargetID(), ev.Items[i].TargetID.String())
		require.Equal(t, w.AmountPaise(), ev.Items[i].AmountPaise)
	}
}

// creditEventsOf decodes the outbox rows of E's topic that belong to tid.
func creditEventsOf[E integrationevents.TenantScoped](t *testing.T, tid tenant.ID) []E {
	t.Helper()
	var zero E
	var out []E
	for _, r := range messagingtest.RowsForTopic(messagingtest.DrainOutbox(t.Context(), t, purchasePool(t)), integrationevents.Topic) {
		if r.Message.Metadata.Get(messaging.HeaderEventType) != zero.Topic() {
			continue
		}
		var ev E
		require.NoError(t, json.Unmarshal(r.Message.Payload, &ev))
		if ev.TenantID().String() == tid.String() {
			out = append(out, ev)
		}
	}
	return out
}

// A cancelled payment is read back cancelled (when, why, by whom), with purchase.payment_cancelled.v1 written in
// the same transaction; the money it had on account is unchanged.
func TestPaymentRepo_CancellationRoundTrips(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	payments := adapters.NewPaymentRepository(purchasePool(t), b.tx)
	now := creditNow()
	p, err := payment.New(payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
		SupplierID: b.supplier.String(), AmountPaise: 9_000, Method: payment.MethodNEFT, PaidOn: now, Now: now})
	require.NoError(t, err)
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return payments.Add(ctx, p) }))
	stored, err := payments.GetByID(ctx, b.tid, p.ID())
	require.NoError(t, err)
	require.Nil(t, stored.CancelledAt())

	by := creditapplication.Author{MembershipID: membership.ID(ids.NewV7().String())}
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return payments.UpdateByID(ctx, b.tid, p.ID(), func(p *payment.Payment) (bool, error) { return true, p.Cancel("keyed twice", by, now) })
	}))
	got, err := payments.GetByID(ctx, b.tid, p.ID())
	require.NoError(t, err)
	require.NotNil(t, got.CancelledAt())
	require.True(t, now.Equal(*got.CancelledAt()))
	require.Equal(t, "keyed twice", got.CancelReason())
	require.Equal(t, by, got.CancelledBy())
	require.Equal(t, int64(9_000), got.OnAccountPaise())
	require.Equal(t, int64(1), got.Version())

	err = payments.UpdateByID(ctx, b.tid, p.ID(), func(p *payment.Payment) (bool, error) { return true, p.Cancel("again", by, now) })
	require.ErrorIs(t, err, payment.ErrAlreadyCancelled)
	events := creditEventsOf[integrationevents.PaymentCancelledV1](t, b.tid)
	require.Len(t, events, 1)
	require.Equal(t, p.ID().String(), events[0].PaymentID.String())
	require.Equal(t, "keyed twice", events[0].Reason)
	require.Equal(t, int64(9_000), events[0].AmountPaise)
}

// LeadKart staff cancel inside the company's operator scope with no membership there (ADR 0080): the payment is read
// back cancelled by the operator person, no member named.
func TestPaymentRepo_OperatorCancellationRoundTrips(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	payments := adapters.NewPaymentRepository(purchasePool(t), b.tx)
	p := b.paidAdvance(9_000)
	operator := creditapplication.Author{OperatorPersonID: ids.NewV7().String()}

	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return payments.UpdateByID(ctx, b.tid, p, func(p *payment.Payment) (bool, error) { return true, p.Cancel("wrong supplier", operator, creditNow()) })
	}))
	got, err := payments.GetByID(ctx, b.tid, p)
	require.NoError(t, err)
	require.NotNil(t, got.CancelledAt())
	require.Equal(t, operator, got.CancelledBy())
}

// A debit note's credit not yet applied is written by its insert (a short note issued at once with no bill) and by
// its updates (a goods return issued later, then part applied), and read back.
func TestDebitNoteRepo_UnappliedRoundTrips(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	notes := adapters.NewDebitNoteRepository(purchasePool(t), b.tx)
	note := func(seq int64, reason debitnote.Reason, line debitnote.LineInput) *debitnote.DebitNote {
		d, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
			SupplierID: b.supplier.String(), Reason: reason, Lines: []debitnote.LineInput{line}, Now: creditNow()})
		require.NoError(t, err)
		require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return notes.Add(ctx, d) }))
		return d
	}
	short := note(1, debitnote.ReasonShort, debitnote.LineInput{Description: "short supply", Qty: 10, RatePaise: 4000, GSTRateBps: 500, CGSTPaise: 1000, SGSTPaise: 1000})
	got, err := notes.GetByID(ctx, b.tid, short.ID())
	require.NoError(t, err)
	require.Positive(t, short.UnappliedPaise())
	require.Equal(t, short.UnappliedPaise(), got.UnappliedPaise(), "issued at once with no bill: all of it is credit")

	ret := note(2, debitnote.ReasonExpired, debitnote.LineInput{ProductID: ids.NewV7().String(), BatchID: ids.NewV7().String(), Qty: 20,
		RatePaise: 4000, GSTRateBps: 500, CGSTPaise: 2000, SGSTPaise: 2000})
	got, err = notes.GetByID(ctx, b.tid, ret.ID())
	require.NoError(t, err)
	require.Zero(t, got.UnappliedPaise(), "a pending note holds no credit")
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		if err := notes.UpdateByID(ctx, b.tid, ret.ID(), func(d *debitnote.DebitNote) (bool, error) { return true, d.Issue(creditNow()) }); err != nil {
			return err
		}
		return notes.UpdateByID(ctx, b.tid, ret.ID(), func(d *debitnote.DebitNote) (bool, error) { return true, d.UseCredit(30_000, creditNow()) })
	}))
	got, err = notes.GetByID(ctx, b.tid, ret.ID())
	require.NoError(t, err)
	require.Equal(t, ret.Amount()-30_000, got.UnappliedPaise())
	require.Equal(t, int64(2), got.Version())
}

// An opening credit's applied amount moves with its outstanding, under the guard that keeps the imported values
// written once, and is read back.
func TestOpeningPayableRepo_AppliedRoundTrips(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	advance := b.post(b.supplier, "", "2026-04-01", -12_000)
	use := func(f func(*openingpayable.OpeningPayable) error) {
		require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
			return b.openings.UpdateByID(ctx, b.tid, advance, func(o *openingpayable.OpeningPayable) (bool, error) { return true, f(o) })
		}))
	}
	use(func(o *openingpayable.OpeningPayable) error { return o.UseCredit(5_000, creditNow()) })
	got, err := b.openings.GetByID(ctx, b.tid, advance)
	require.NoError(t, err)
	require.Equal(t, int64(5_000), got.AppliedPaise())
	require.Equal(t, int64(-7_000), got.OutstandingPaise())

	use(func(o *openingpayable.OpeningPayable) error { return o.RestoreCredit(2_000, creditNow()) })
	got, err = b.openings.GetByID(ctx, b.tid, advance)
	require.NoError(t, err)
	require.Equal(t, int64(3_000), got.AppliedPaise())
	require.Equal(t, int64(-9_000), got.OutstandingPaise())
	require.Equal(t, int64(2), got.Version())
}

// The two reads of the settlement (an entry with its reversal, a source's live applications) read their keys under
// a custom and a generic plan, with realistic statistics (5 companies, 6,000 applications each over 200 suppliers,
// ten per source, every tenth reversed): the entry by its primary key, a source's entries through
// idx_purchase_credit_apps_source, and each reversal probed through uq_purchase_credit_applications_reverses.
// Never a sequential scan.
func TestCreditApplicationReads_UseTheirKeysUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	for _, s := range []string{
		// source md5('src' || (g % 3000)) keeps g % 5, so each source is one company's, with ten applications
		`INSERT INTO purchase.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, applied_on,
		        created_at, created_by_membership_id)
		   SELECT md5('ca' || g)::uuid, md5('cpk' || (g % 5))::uuid, md5('sup' || (1 + g % 200))::uuid, 'payment', md5('src' || (g % 3000))::uuid,
		          'bill', md5('tgt' || g)::uuid, 100, current_date, now() - (g || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, reverses_id,
		        reason, applied_on, created_at, created_by_membership_id)
		   SELECT md5('rev' || g)::uuid, md5('cpk' || (g % 5))::uuid, md5('sup' || (1 + g % 200))::uuid, 'payment', md5('src' || (g % 3000))::uuid,
		          'bill', md5('tgt' || g)::uuid, 100, md5('ca' || g)::uuid, 'undone', current_date, now() - (g || ' seconds')::interval, gen_random_uuid()
		   FROM generate_series(10, 30000, 10) g`,
		`ANALYZE purchase.credit_applications`,
	} {
		_, err = owner.Exec(ctx, s)
		require.NoError(t, err)
	}
	var tid, app, source string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('cpk0')::uuid::text, md5('ca10')::uuid::text, md5('src10')::uuid::text`).Scan(&tid, &app, &source))
	byID := pgtest.UniqueKeysWith(t, purchasePool(t), "purchase.credit_applications", "id")
	reversal := pgtest.UniqueKeysWith(t, purchasePool(t), "purchase.credit_applications", "reverses_id")

	for _, tc := range []struct {
		name  string
		named map[string]any
		check func(t *testing.T, plan, what string)
	}{
		{"GetCreditApplication", map[string]any{"tenant_id": tid, "id": app}, func(t *testing.T, plan, what string) {
			t.Helper()
			byID.RequireKeyReadsToProbe(t, plan, what)
			reversal.RequireKeyReadsToProbe(t, plan, what)
		}},
		{"ListLiveCreditApplicationsBySource", map[string]any{"tenant_id": tid, "source_id": source}, func(t *testing.T, plan, what string) {
			t.Helper()
			require.Contains(t, pgtest.IndexNames(plan), "idx_purchase_credit_apps_source", "%s reads the source's entries through its index:\n%s", what, plan)
			reversal.RequireKeyReadsToProbe(t, plan, what)
		}},
	} {
		st := pgtest.ShippedStatement(t, "sql/credit_applications.sql", tc.name)
		for mode, got := range st.PlanBoth(t, purchasePool(t), tid, st.Args(t, nil, tc.named)...) {
			what := tc.name + " " + mode
			tc.check(t, got, what)
			require.Empty(t, seqScanned(t, got), "%s scans sequentially:\n%s", what, got)
		}
	}
}

// seqScanned names the relations a plan scans sequentially.
func seqScanned(t *testing.T, plan string) []string {
	t.Helper()
	var out []string
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		if n.NodeType == "Seq Scan" {
			out = append(out, n.Relation)
		}
	})
	return out
}

// creditDay is the business day of the apply-credit integration tests: the documents are dated before it.
var creditDay = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)

// applyCredit is the apply handler over the real adapters, its transactions run by uow.
func (b openingBooks) applyCredit(uow pg.TenantUnitOfWork) command.ApplyCreditHandler {
	pool := purchasePool(b.t)
	return command.NewApplyCreditHandler(uow, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, b.tx), adapters.NewCreditApplicationRepository(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx),
		adapters.NewBillRepository(pool, b.tx), b.openings, adapters.NewDebitNoteRepository(pool, b.tx), time.Now, newApplicationID)
}

// applyPayment is the command applying payment p of b's supplier to lines on the business day.
func (b openingBooks) applyPayment(p payment.ID, lines ...creditapplication.Line) command.ApplyCreditCommand {
	return command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor}, PartyID: b.supplier.String(),
		SourceKind: creditapplication.SourcePayment, SourceID: p.String(), Today: creditDay, Lines: lines}
}

// paidAdvance records a payment of amount to b's supplier on 2026-12-01, all of it on account.
func (b openingBooks) paidAdvance(amount int64) payment.ID {
	b.t.Helper()
	p, err := payment.New(payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
		SupplierID: b.supplier.String(), AmountPaise: amount, Method: payment.MethodNEFT, PaidOn: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Now: creditNow()})
	require.NoError(b.t, err)
	require.NoError(b.t, b.underMoneyLock(supplier.ID(p.SupplierID()), func(ctx context.Context) error {
		return adapters.NewPaymentRepository(purchasePool(b.t), b.tx).Add(ctx, p)
	}))
	return p.ID()
}

// billOwing posts bill number seq of b's supplier, dated 2026-11-20, owing owed (one material line, no GST),
// over the receipt it bills.
func (b openingBooks) billOwing(seq, owed int64) bill.ID {
	b.t.Helper()
	billDate := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	grn, err := goodsreceipt.New(goodsreceipt.NewInput{ID: goodsreceipt.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
		SupplierID: b.supplier.String(), SupplierRef: "DC-1", ReceivedOn: billDate, Now: creditNow(),
		Lines: []goodsreceipt.LineInput{{Kind: goodsreceipt.LineMaterial, ItemID: ids.NewV7().String(), RatePaise: owed, ReceivedQty: 1}}})
	require.NoError(b.t, err)
	require.NoError(b.t, adapters.NewGoodsReceiptRepository(purchasePool(b.t), b.tx).Add(b.t.Context(), grn))
	bl, err := bill.New(bill.NewInput{ID: bill.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
		SupplierID: b.supplier.String(), InvoiceNo: "INV/" + ids.NewV7().String()[28:], BillDate: billDate, InvoiceTotalPaise: owed,
		Terms: bill.Terms{SupplierState: "29", CompanyState: "29", PaymentTermsDays: 30, InvoiceTotalTolerancePaise: 100},
		Lines: []bill.LineInput{{GRNID: grn.ID().String(), GRNLineNo: 1, Kind: "material", ItemID: ids.NewV7().String(), Qty: 1, RatePaise: owed, ReferenceRatePaise: owed}},
		Now:   creditNow()})
	require.NoError(b.t, err)
	require.NoError(b.t, adapters.NewBillRepository(purchasePool(b.t), b.tx).Add(b.t.Context(), bl))
	return bl.ID()
}

func (b openingBooks) owed(id bill.ID) int64 {
	b.t.Helper()
	got, err := adapters.NewBillRepository(purchasePool(b.t), b.tx).GetByID(b.t.Context(), b.tid, id)
	require.NoError(b.t, err)
	return got.Outstanding()
}

func (b openingBooks) onAccountOf(id payment.ID) int64 {
	b.t.Helper()
	got, err := adapters.NewPaymentRepository(purchasePool(b.t), b.tx).GetByID(b.t.Context(), b.tid, id)
	require.NoError(b.t, err)
	return got.OnAccountPaise()
}

// holdingUoW runs a write in a tenant transaction and, once the write has done its work, holds the transaction
// open (its row locks held) until release closes: it hands its backend pid to holder first.
type holdingUoW struct {
	tx      *pg.Transactor
	holder  chan<- uint32
	release <-chan struct{}
}

func (u holdingUoW) WithinTenantTx(ctx context.Context, tenantID string, fn func(ctx context.Context) error) error {
	return u.tx.WithinTenantTx(ctx, tenantID, func(ctx context.Context) error {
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

// Review Focus 1: two people apply one payment's money on account at once, 6,000 each of 10,000. The second waits
// on the supplier's money lock (it is queued behind the first, as Postgres reports it), then finds 4,000 left and is
// refused exceeds_credit; the money on account never goes below zero and its bill is untouched.
func TestApplyCredit_ConcurrentWritersOfOneSourceQueue(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	p := b.paidAdvance(10_000)
	firstBill, secondBill := b.billOwing(1, 8_000), b.billOwing(2, 8_000)

	holder, release := make(chan uint32, 1), make(chan struct{})
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- b.applyCredit(holdingUoW{tx: b.tx, holder: holder, release: release}).Handle(ctx,
			b.applyPayment(p, creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: firstBill.String(), AmountPaise: 6_000}))
	}()
	var pid uint32
	select {
	case pid = <-holder:
	case err := <-firstDone:
		t.Fatalf("the first writer ended before holding its locks: %v", err)
	}

	proceeded := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		err := b.applyCredit(b.tx).Handle(ctx,
			b.applyPayment(p, creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: secondBill.String(), AmountPaise: 6_000}))
		close(proceeded)
		secondDone <- err
	}()
	if err := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), queuedOnMoneyLock, pid, proceeded); err != nil {
		close(release)
		t.Fatalf("the second writer must queue behind the first's lock on the supplier's money: %v", err)
	}
	close(release)
	require.NoError(t, <-firstDone)
	require.ErrorIs(t, <-secondDone, creditapplication.ErrExceedsCredit)

	require.Equal(t, int64(4_000), b.onAccountOf(p))
	require.Equal(t, int64(2_000), b.owed(firstBill))
	require.Equal(t, int64(8_000), b.owed(secondBill), "the refused write left its bill as it was")
	live, err := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx).ListLiveBySource(ctx, b.tid, p.String())
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Len(t, creditEventsOf[integrationevents.CreditAppliedV1](t, b.tid), 1)
}

// A write of three applications whose second line is refused (more than its bill owes) writes nothing: the first
// bill, settled under its lock before the refusal, the payment's money on account, the applications and the outbox
// all stay as they were (the transaction rolls back).
func TestApplyCredit_RefusalWritesNothing(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	p := b.paidAdvance(10_000)
	bills := []bill.ID{b.billOwing(1, 3_000), b.billOwing(2, 3_000), b.billOwing(3, 3_000)}
	slices.Sort(bills) // the refused line is locked after the first one is settled

	err := b.applyCredit(b.tx).Handle(ctx, b.applyPayment(p,
		creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: bills[0].String(), AmountPaise: 3_000},
		creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: bills[1].String(), AmountPaise: 3_001},
		creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: bills[2].String(), AmountPaise: 1_000}))
	var le *settlement.LineError
	require.ErrorAs(t, err, &le)
	require.Equal(t, 1, le.Index)
	require.Equal(t, "amount_paise", le.Field)
	require.ErrorIs(t, err, creditapplication.ErrExceedsOutstanding)

	require.Equal(t, int64(10_000), b.onAccountOf(p))
	for _, id := range bills {
		got, gerr := adapters.NewBillRepository(purchasePool(t), b.tx).GetByID(ctx, b.tid, id)
		require.NoError(t, gerr)
		require.Zero(t, got.Paid(), "bill %s", id)
		require.Zero(t, got.Version(), "bill %s", id)
	}
	live, err := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx).ListLiveBySource(ctx, b.tid, p.String())
	require.NoError(t, err)
	require.Empty(t, live, "no row in credit_applications")
	require.Empty(t, creditEventsOf[integrationevents.CreditAppliedV1](t, b.tid), "no outbox row")
}

// An opening credit applied to an opening bill through the real adapters: the credit's applied amount and the
// bill's payment persist (the opening guard trigger lets applied_paise move, F2), and one application is written.
func TestApplyCredit_OpeningCreditPersists(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	credit := b.post(b.supplier, "", "2026-04-01", -12_000)
	owed := b.post(b.supplier, "OLD-1", "2026-05-10", 50_000)

	require.NoError(t, b.applyCredit(b.tx).Handle(ctx, command.ApplyCreditCommand{TenantID: b.tid,
		Author: creditapplication.Author{MembershipID: b.actor}, PartyID: b.supplier.String(), SourceKind: creditapplication.SourceOpening,
		SourceID: credit.String(), Today: creditDay,
		Lines: []creditapplication.Line{{TargetKind: creditapplication.TargetOpening, TargetID: owed.String(), AmountPaise: 5_000}}}))

	src, err := b.openings.GetByID(ctx, b.tid, credit)
	require.NoError(t, err)
	require.Equal(t, int64(5_000), src.AppliedPaise())
	require.Equal(t, int64(-7_000), src.OutstandingPaise())
	tgt, err := b.openings.GetByID(ctx, b.tid, owed)
	require.NoError(t, err)
	require.Equal(t, int64(5_000), tgt.PaidPaise())
	require.Equal(t, int64(45_000), tgt.OutstandingPaise())
	live, err := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx).ListLiveBySource(ctx, b.tid, credit.String())
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Equal(t, creditapplication.SourceOpening, live[0].SourceKind())
}

// An issued debit note with no bill applied to a bill through the real adapters: the note's unapplied amount and the
// bill's debit persist, and one application is written.
func TestApplyCredit_DebitNotePersists(t *testing.T) {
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
	require.NoError(t, b.applyCredit(b.tx).Handle(ctx, command.ApplyCreditCommand{TenantID: b.tid,
		Author: creditapplication.Author{MembershipID: b.actor}, PartyID: b.supplier.String(), SourceKind: creditapplication.SourceDebitNote,
		SourceID: note.ID().String(), Today: time.Now().UTC().AddDate(0, 0, 1),
		Lines: []creditapplication.Line{{TargetKind: creditapplication.TargetBill, TargetID: owed.String(), AmountPaise: 3_000}}}))

	got, err := notes.GetByID(ctx, b.tid, note.ID())
	require.NoError(t, err)
	require.Equal(t, int64(1_000), got.UnappliedPaise())
	bl, err := adapters.NewBillRepository(purchasePool(t), b.tx).GetByID(ctx, b.tid, owed)
	require.NoError(t, err)
	require.Equal(t, int64(3_000), bl.Debited())
	require.Zero(t, bl.Paid())
	require.Equal(t, int64(5_000), bl.Outstanding())
	live, err := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx).ListLiveBySource(ctx, b.tid, note.ID().String())
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Equal(t, creditapplication.SourceDebitNote, live[0].SourceKind())
}

// pausingBills is a bill repository whose writer stops before it locks a bill: it hands its backend pid to held (the
// rows it locked before stay held) and goes on once resume closes.
type pausingBills struct {
	bill.Repository
	held   chan<- uint32
	resume <-chan struct{}
}

func (r pausingBills) UpdateByID(ctx context.Context, tid tenant.ID, id bill.ID, fn func(*bill.Bill) (bool, error)) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return errors.New("pausingBills: no transaction on the context")
	}
	r.held <- tx.Conn().PgConn().PID()
	select { // a test that dies first cancels ctx, which rolls the transaction back
	case <-r.resume:
	case <-ctx.Done():
		return ctx.Err()
	}
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

// I1 (final review), under one lock per supplier: writer A applies a payment to bill X and also names the opening
// credit O as a target, while writer B applies O itself to X. B holds the supplier's money lock and O (its source) and
// is held before X. A queues on the supplier's money lock, holding nothing (once, A would have locked X first and
// queued for O while B queued for X: 40P01). B settles X and commits; A then takes the lock, refuses O (a credit
// opening is no target) and writes nothing.
func TestApplyCredit_ACreditOpeningNamedAsATargetNeverDeadlocksItsOwnApply(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	pool := purchasePool(t)
	p := b.paidAdvance(10_000)
	x := b.billOwing(1, 8_000)
	o := b.post(b.supplier, "", "2026-04-01", -5_000) // an opening advance (a credit)

	held, resume := make(chan uint32, 1), make(chan struct{})
	bDone := make(chan error, 1)
	go func() {
		writerB := command.NewApplyCreditHandler(b.tx, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, b.tx), adapters.NewCreditApplicationRepository(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx),
			pausingBills{Repository: adapters.NewBillRepository(pool, b.tx), held: held, resume: resume}, b.openings,
			adapters.NewDebitNoteRepository(pool, b.tx), time.Now, newApplicationID)
		bDone <- writerB.Handle(ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
			PartyID: b.supplier.String(), SourceKind: creditapplication.SourceOpening, SourceID: o.String(), Today: creditDay,
			Lines: []creditapplication.Line{{TargetKind: creditapplication.TargetBill, TargetID: x.String(), AmountPaise: 3_000}}})
	}()
	var holderB uint32
	select {
	case holderB = <-held:
	case err := <-bDone:
		t.Fatalf("writer B ended before it held its source: %v", err)
	}

	aEnded := make(chan struct{})
	aDone := make(chan error, 1)
	go func() {
		err := b.applyCredit(b.tx).Handle(ctx, b.applyPayment(p,
			creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: x.String(), AmountPaise: 1_000},
			creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: o.String(), AmountPaise: 1_000}))
		close(aEnded)
		aDone <- err
	}()
	queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), queuedOnMoneyLock, holderB, aEnded)
	close(resume)
	errA, errB := <-aDone, <-bDone

	require.False(t, pg.IsDeadlock(errA), "writer A was aborted as a deadlock victim: %v", errA)
	require.False(t, pg.IsDeadlock(errB), "writer B was aborted as a deadlock victim: %v", errB)
	require.NoError(t, queued, "writer A must queue on the supplier's money lock B holds")
	var le *settlement.LineError
	require.ErrorAs(t, errA, &le)
	require.Equal(t, 1, le.Index)
	require.Equal(t, "target_id", le.Field)
	require.ErrorIs(t, errA, creditapplication.ErrTargetNotOpen)
	require.NoError(t, errB)
	require.Equal(t, int64(10_000), b.onAccountOf(p), "writer A's refusal wrote nothing")
	require.Equal(t, int64(5_000), b.owed(x), "only writer B's 3,000 settled the bill")
}

// M1 (final review): a payment entered with its applications reaches the outbox cause before effect: the payment
// is recorded first, then each bill it pays in full, then its applications.
func TestRecordPayment_OutboxOrdersThePaymentFirst(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	pool := purchasePool(t)
	first, second := b.billOwing(1, 5_000), b.billOwing(2, 5_000)
	before := len(tenantEventTypes(t, b.tid))
	record := command.NewRecordPaymentHandler(b.tx, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx), adapters.NewCreditApplicationRepository(pool, b.tx),
		adapters.NewBillRepository(pool, b.tx), b.openings, adapters.NewSupplierRepository(pool, b.tx), adapters.PaymentReader{Reader: b.reader},
		adapters.NewDocumentNumberAllocator(pool), time.Now, func() payment.ID { return payment.ID(ids.NewV7().String()) }, newApplicationID)

	_, err := record.Handle(t.Context(), command.RecordPaymentCommand{TenantID: b.tid, Actor: b.actor, Author: creditapplication.Author{MembershipID: b.actor},
		SupplierID: b.supplier.String(), AmountPaise: 10_000, Method: payment.MethodNEFT, PaidOn: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Applications: []creditapplication.Line{
			{TargetKind: creditapplication.TargetBill, TargetID: first.String(), AmountPaise: 5_000},
			{TargetKind: creditapplication.TargetBill, TargetID: second.String(), AmountPaise: 5_000},
		}})
	require.NoError(t, err)

	billPaid := integrationevents.BillPaidV1{}.Topic()
	require.Equal(t, []string{integrationevents.SupplierPaidV1{}.Topic(), billPaid, billPaid, integrationevents.CreditAppliedV1{}.Topic()},
		tenantEventTypes(t, b.tid)[before:])
}

// A payment entered with applications whose second line is refused (more than its bill owes) writes nothing: the
// payment, written before its lines are settled, the first bill, settled before the refusal, the applications and
// the outbox all stay as they were (the transaction rolls back).
func TestRecordPayment_RefusalWritesNothing(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	pool := purchasePool(t)
	first, second := b.billOwing(1, 5_000), b.billOwing(2, 3_000)
	before := len(tenantEventTypes(t, b.tid))
	record := command.NewRecordPaymentHandler(b.tx, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx), adapters.NewCreditApplicationRepository(pool, b.tx),
		adapters.NewBillRepository(pool, b.tx), b.openings, adapters.NewSupplierRepository(pool, b.tx), adapters.PaymentReader{Reader: b.reader},
		adapters.NewDocumentNumberAllocator(pool), time.Now, func() payment.ID { return payment.ID(ids.NewV7().String()) }, newApplicationID)

	_, err := record.Handle(t.Context(), command.RecordPaymentCommand{TenantID: b.tid, Actor: b.actor, Author: creditapplication.Author{MembershipID: b.actor},
		SupplierID: b.supplier.String(), AmountPaise: 10_000, Method: payment.MethodNEFT, PaidOn: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Applications: []creditapplication.Line{
			{TargetKind: creditapplication.TargetBill, TargetID: first.String(), AmountPaise: 5_000},
			{TargetKind: creditapplication.TargetBill, TargetID: second.String(), AmountPaise: 3_001},
		}})
	var le *settlement.LineError
	require.ErrorAs(t, err, &le)
	require.Equal(t, 1, le.Index)
	require.ErrorIs(t, err, creditapplication.ErrExceedsOutstanding)

	require.Equal(t, int64(5_000), b.owed(first), "the bill settled before the refusal is as it was")
	require.Equal(t, int64(3_000), b.owed(second))
	require.Zero(t, b.paymentRows(), "no payment row")
	require.Empty(t, tenantEventTypes(t, b.tid)[before:], "no outbox row: not the payment's, a bill's or the applications'")

	// the count sees a payment that was written: the same payment applied to nothing is one row
	_, err = record.Handle(t.Context(), command.RecordPaymentCommand{TenantID: b.tid, Actor: b.actor, Author: creditapplication.Author{MembershipID: b.actor},
		SupplierID: b.supplier.String(), AmountPaise: 10_000, Method: payment.MethodNEFT, PaidOn: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)})
	require.NoError(t, err)
	require.Equal(t, 1, b.paymentRows(), "a recorded payment is one row")
}

// paymentRows counts the supplier's payment rows, cancelled or not, as the shipped payments list read returns them.
func (b openingBooks) paymentRows() int {
	b.t.Helper()
	scan, err := adapters.PaymentReader{Reader: b.reader}.ListPage(b.t.Context(), b.tid, query.PaymentFilter{SupplierID: b.supplier.String()},
		listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 100)
	require.NoError(b.t, err)
	return len(scan.Rows)
}

// The balances record payment checks its lines against (ListTargetBalances) are the targets' own, as their
// repositories read them: a bill's review hold, date and outstanding, an opening payable's kind, open amount, date and
// outstanding. Another company's row, an unknown id and an id that is no uuid answer nothing.
func TestTargetBalances_AreTheTargetsOwn(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	other := newOpeningBooks(t)
	pool := purchasePool(t)
	owing := b.billOwing(1, 5_000)
	bill2 := b.billOwing(2, 3_000)
	open := b.post(b.supplier, "OLD-1", "2026-10-31", 7_000)
	credit := b.post(b.supplier, "ADV-1", "2026-10-31", -2_000)
	theirs := other.billOwing(1, 4_000)
	reader := adapters.NewTargetPartyReader(pool, b.tx)

	bills, openings, err := reader.TargetBalances(t.Context(), b.tid,
		[]string{owing.String(), bill2.String(), theirs.String(), ids.NewV7().String(), "no-uuid"}, []string{open.String(), credit.String()})
	require.NoError(t, err)

	billRepo := adapters.NewBillRepository(pool, b.tx)
	require.Len(t, bills, 2)
	for _, id := range []bill.ID{owing, bill2} {
		whole, err := billRepo.GetByID(t.Context(), b.tid, id)
		require.NoError(t, err)
		require.Equal(t, whole.Balance(), bills[id.String()])
	}
	require.Len(t, openings, 2)
	for _, id := range []openingpayable.ID{open, credit} {
		whole, err := b.openings.GetByID(t.Context(), b.tid, id)
		require.NoError(t, err)
		require.Equal(t, whole.Balance(), openings[id.String()])
	}
	require.True(t, openings[credit.String()].IsCredit())
}

// P1 (owner 2026-12-16): a supplier payment refuses a non-empty reference the company already recorded, as a
// customer receipt does. The repeat is refused by the insert, after every other check: it takes no number and writes
// nothing (no payment row, no bill settled, no outbox row). An empty reference repeats freely, and so does a
// reference another company recorded.
func TestRecordPayment_ARepeatedReferenceIsRefused(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	other := newOpeningBooks(t)
	pool := purchasePool(t)
	owed := b.billOwing(1, 5_000)
	recordOf := func(books openingBooks) command.RecordPaymentHandler {
		return command.NewRecordPaymentHandler(books.tx, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, books.tx), adapters.NewPaymentRepository(pool, books.tx),
			adapters.NewCreditApplicationRepository(pool, books.tx), adapters.NewBillRepository(pool, books.tx), books.openings, adapters.NewSupplierRepository(pool, books.tx),
			adapters.PaymentReader{Reader: books.reader}, adapters.NewDocumentNumberAllocator(pool), time.Now, func() payment.ID { return payment.ID(ids.NewV7().String()) }, newApplicationID)
	}
	pay := func(books openingBooks, ref string, lines ...creditapplication.Line) (command.RecordPaymentResult, error) {
		return recordOf(books).Handle(t.Context(), command.RecordPaymentCommand{TenantID: books.tid, Actor: books.actor, Author: creditapplication.Author{MembershipID: books.actor},
			SupplierID: books.supplier.String(), AmountPaise: 10_000, Method: payment.MethodNEFT, Reference: ref, PaidOn: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			Applications: lines})
	}

	first, err := pay(b, "UTR-77")
	require.NoError(t, err)
	require.Equal(t, "PAY-0001", first.Number)
	before := len(tenantEventTypes(t, b.tid))

	_, err = pay(b, " UTR-77 ", creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: owed.String(), AmountPaise: 5_000})
	require.ErrorIs(t, err, payment.ErrDuplicateReference, "the reference is trimmed before it is compared")
	require.Equal(t, 1, b.paymentRows(), "the repeat wrote no payment")
	require.Equal(t, int64(5_000), b.owed(owed), "its line settled nothing")
	require.Empty(t, tenantEventTypes(t, b.tid)[before:], "no outbox row")

	next, err := pay(b, "UTR-78")
	require.NoError(t, err)
	require.Equal(t, "PAY-0002", next.Number, "the refused repeat took no number")

	for range 2 {
		_, err = pay(b, "")
		require.NoError(t, err, "an empty reference repeats freely")
	}
	_, err = pay(other, "UTR-77")
	require.NoError(t, err, "another company's payment may carry the reference")
}

// O1 (controller ruling 2026-12-16): one live payment per reference. A payment keyed wrong is cancelled and recorded
// again with the same UTR: the cancelled one's reference does not count. A second live one is refused.
func TestRecordPayment_ACancelledPaymentsReferenceMayBeRecordedAgain(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	pool := purchasePool(t)
	record := command.NewRecordPaymentHandler(b.tx, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx),
		adapters.NewCreditApplicationRepository(pool, b.tx), adapters.NewBillRepository(pool, b.tx), b.openings, adapters.NewSupplierRepository(pool, b.tx),
		adapters.PaymentReader{Reader: b.reader}, adapters.NewDocumentNumberAllocator(pool), time.Now, func() payment.ID { return payment.ID(ids.NewV7().String()) }, newApplicationID)
	pay := func() (command.RecordPaymentResult, error) {
		return record.Handle(t.Context(), command.RecordPaymentCommand{TenantID: b.tid, Actor: b.actor, Author: creditapplication.Author{MembershipID: b.actor},
			SupplierID: b.supplier.String(), AmountPaise: 10_000, Method: payment.MethodNEFT, Reference: "UTR-77", PaidOn: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)})
	}

	wrong, err := pay()
	require.NoError(t, err)
	require.NoError(t, b.cancelPayment(b.tx).Handle(t.Context(), b.cancelCmd(wrong.PaymentID, "keyed the wrong amount")))

	again, err := pay()
	require.NoError(t, err, "the cancelled payment's reference is free: the correction is recorded with the same UTR")
	require.Equal(t, "PAY-0002", again.Number)
	_, err = pay()
	require.ErrorIs(t, err, payment.ErrDuplicateReference, "one live payment per reference")
	require.Equal(t, 2, b.paymentRows(), "the cancelled payment and its correction")
}
