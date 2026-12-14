//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — credit applications (append-only, one reversal per application) and the stored credit of
// payments, debit notes and opening payables, with their events in the outbox, on real Postgres under RLS.
// arch-test:raw-sql-justified — the plan gate seeds thousands of applications in one statement as the schema owner
// (foreign keys off: the plan, not the document graph, is under test) and plans the SHIPPED statement text.

package adapters_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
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
	b := newOpeningBooks(t)
	ctx := t.Context()
	repo := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx)
	source := ids.NewV7().String()
	batch := b.applyFrom(source, creditapplication.TargetBill, creditapplication.TargetOpening)
	written := batch.Applications()
	require.NoError(t, repo.Add(ctx, batch))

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
	reversal, err := creditapplication.NewReversal(first, "applied to the wrong bill", operator, creditNow(), newApplicationID())
	require.NoError(t, err)
	rev := reversal.Applications()[0]
	require.NoError(t, repo.Add(ctx, reversal))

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
	b := newOpeningBooks(t)
	ctx := t.Context()
	repo := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx)
	batch := b.applyFrom(ids.NewV7().String(), creditapplication.TargetBill)
	require.NoError(t, repo.Add(ctx, batch))
	app, err := repo.GetByID(ctx, b.tid, batch.Applications()[0].ID())
	require.NoError(t, err)

	reverse := func() *creditapplication.Batch {
		r, rerr := creditapplication.NewReversal(app, "keyed twice", creditapplication.Author{MembershipID: b.actor}, creditNow(), newApplicationID())
		require.NoError(t, rerr)
		return r
	}
	first, second := reverse(), reverse()
	require.NoError(t, repo.Add(ctx, first))
	secondID := second.Applications()[0].ID()
	require.ErrorIs(t, repo.Add(ctx, second), creditapplication.ErrAlreadyReversed)

	_, err = repo.GetByID(ctx, b.tid, secondID)
	require.ErrorIs(t, err, creditapplication.ErrNotFound, "the refused reversal wrote nothing")
	got, err := repo.GetByID(ctx, b.tid, app.ID())
	require.NoError(t, err)
	require.Equal(t, first.Applications()[0].ID(), got.ReversedByID())
	require.Len(t, creditEventsOf[integrationevents.CreditApplicationReversedV1](t, b.tid, "purchase.credit_application_reversed.v1"), 1)
}

// One write of three applications is one purchase.credit_applied.v1, its items in the order the write named them.
func TestCreditApplicationRepo_AddDrainsOneOutboxRow(t *testing.T) {
	b := newOpeningBooks(t)
	repo := adapters.NewCreditApplicationRepository(purchasePool(t), b.tx)
	source := ids.NewV7().String()
	batch := b.applyFrom(source, creditapplication.TargetBill, creditapplication.TargetOpening, creditapplication.TargetBill)
	written := batch.Applications()
	require.NoError(t, repo.Add(t.Context(), batch))

	got := creditEventsOf[integrationevents.CreditAppliedV1](t, b.tid, "purchase.credit_applied.v1")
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

// creditEventsOf decodes the outbox rows of one event type that belong to tid.
func creditEventsOf[E integrationevents.TenantScoped](t *testing.T, tid tenant.ID, eventType string) []E {
	t.Helper()
	var out []E
	for _, r := range messagingtest.RowsForTopic(messagingtest.DrainOutbox(t.Context(), t, purchasePool(t)), integrationevents.Topic) {
		if r.Message.Metadata.Get(messaging.HeaderEventType) != eventType {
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
	b := newOpeningBooks(t)
	ctx := t.Context()
	payments := adapters.NewPaymentRepository(purchasePool(t), b.tx)
	now := creditNow()
	p, err := payment.New(payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
		SupplierID: b.supplier.String(), AmountPaise: 9_000, Method: payment.MethodNEFT, PaidOn: now, Now: now})
	require.NoError(t, err)
	require.NoError(t, payments.Add(ctx, p))
	stored, err := payments.GetByID(ctx, b.tid, p.ID())
	require.NoError(t, err)
	require.Nil(t, stored.CancelledAt())

	by := membership.ID(ids.NewV7().String())
	require.NoError(t, payments.UpdateByID(ctx, b.tid, p.ID(), func(p *payment.Payment) (bool, error) {
		return true, p.Cancel("keyed twice", by, now)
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
	events := creditEventsOf[integrationevents.PaymentCancelledV1](t, b.tid, "purchase.payment_cancelled.v1")
	require.Len(t, events, 1)
	require.Equal(t, p.ID().String(), events[0].PaymentID.String())
	require.Equal(t, "keyed twice", events[0].Reason)
	require.Equal(t, int64(9_000), events[0].AmountPaise)
}

// A debit note's credit not yet applied is written by its insert (a short note issued at once with no bill) and by
// its updates (a goods return issued later, then part applied), and read back.
func TestDebitNoteRepo_UnappliedRoundTrips(t *testing.T) {
	b := newOpeningBooks(t)
	ctx := t.Context()
	notes := adapters.NewDebitNoteRepository(purchasePool(t), b.tx)
	note := func(seq int64, reason debitnote.Reason, line debitnote.LineInput) *debitnote.DebitNote {
		d, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
			SupplierID: b.supplier.String(), Reason: reason, Lines: []debitnote.LineInput{line}, Now: creditNow()})
		require.NoError(t, err)
		require.NoError(t, notes.Add(ctx, d))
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
	require.NoError(t, notes.UpdateByID(ctx, b.tid, ret.ID(), func(d *debitnote.DebitNote) (bool, error) { return true, d.Issue(creditNow()) }))
	require.NoError(t, notes.UpdateByID(ctx, b.tid, ret.ID(), func(d *debitnote.DebitNote) (bool, error) { return true, d.UseCredit(30_000, creditNow()) }))
	got, err = notes.GetByID(ctx, b.tid, ret.ID())
	require.NoError(t, err)
	require.Equal(t, ret.Amount()-30_000, got.UnappliedPaise())
	require.Equal(t, int64(2), got.Version())
}

// An opening credit's applied amount moves with its outstanding, under the guard that keeps the imported values
// written once, and is read back.
func TestOpeningPayableRepo_AppliedRoundTrips(t *testing.T) {
	b := newOpeningBooks(t)
	ctx := t.Context()
	advance := b.post(b.supplier, "", "2026-04-01", -12_000)
	use := func(f func(*openingpayable.OpeningPayable) error) {
		require.NoError(t, b.openings.UpdateByID(ctx, b.tid, advance, func(o *openingpayable.OpeningPayable) (bool, error) { return true, f(o) }))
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
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "purchase.credit_applications", Where: `tenant_id IN (SELECT md5('cpk' || g)::uuid FROM generate_series(0, 4) g)`})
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

	for _, tc := range []struct {
		name  string
		named map[string]any
		check func(t *testing.T, plan, what string)
	}{
		{"GetCreditApplication", map[string]any{"tenant_id": tid, "id": app}, func(t *testing.T, plan, what string) {
			t.Helper()
			byID.RequireKeyReadsToProbe(t, plan, what)
			requireReversalProbe(t, plan, what)
		}},
		{"ListLiveCreditApplicationsBySource", map[string]any{"tenant_id": tid, "source_id": source}, func(t *testing.T, plan, what string) {
			t.Helper()
			require.Contains(t, pgtest.IndexNames(plan), "idx_purchase_credit_apps_source", "%s reads the source's entries through its index:\n%s", what, plan)
			requireReversalProbe(t, plan, what)
		}},
	} {
		st := pgtest.ShippedStatement(t, "sql/credit_applications.sql", tc.name)
		args := st.Args(t, nil, tc.named)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := purchasePool(t).Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, dbtx, tid)
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			what := tc.name + " " + mode
			tc.check(t, got, what)
			require.Empty(t, seqScanned(got), "%s scans sequentially:\n%s", what, got)
		}
	}
}

// requireReversalProbe requires the plan to look an entry's reversal up through uq_purchase_credit_applications_reverses
// with both key columns fixed by equality, and through nothing else. The key's two columns are all the anti-join
// reads, so the probe may be index-only (pgtest.UniqueKeys.RequireProbes takes only an Index Scan).
func requireReversalProbe(t *testing.T, plan, what string) {
	t.Helper()
	probes := 0
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		if n.IndexName != "uq_purchase_credit_applications_reverses" {
			return
		}
		probes++
		require.Contains(t, []string{"Index Scan", "Index Only Scan"}, n.NodeType, "%s probes the reversal key by %s:\n%s", what, n.NodeType, plan)
		require.Regexp(t, `\btenant_id = .*\breverses_id = `, n.IndexCond, "%s walks the reversal key without both columns fixed:\n%s", what, plan)
	})
	require.Positive(t, probes, "%s never probes the reversal key:\n%s", what, plan)
}
