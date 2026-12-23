//go:build integration

// arch-test:no-timeout-needed — per-test clone database; every call is a short transaction.
// arch-test:sql-contract — the receivable scan: candidates, the stamp-plus-outbox write and the plans, on real Postgres under RLS.

package adapters_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/jobs"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// An invoice that falls due the next day is alerted once: the stamp and the outbox event are one
// transaction, a second scan the same day raises nothing, and another company's scan sees nothing of it.
func TestReceivableScan_AlertsOncePerTierThroughTheOutbox(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor) // due 2027-01-01
	seedInvoiceGraph(t, tx, other, actor)
	repo := adapters.NewReceivableScanRepository(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC) // the default company's business day is 2026-12-31: one day to go
	scanner := jobs.NewScanner(repo, policy, slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return at })

	tenants, err := repo.ListTenants(t.Context())
	require.NoError(t, err)
	require.Contains(t, tenants, uuid.MustParse(tid.String()))

	n, err := scanner.ScanTenant(t.Context(), uuid.MustParse(tid.String()))
	require.NoError(t, err)
	require.Equal(t, 1, n)
	n, err = scanner.ScanTenant(t.Context(), uuid.MustParse(tid.String()))
	require.NoError(t, err)
	require.Zero(t, n, "the stamp makes a second scan of the same day a no-op")

	var seen []integrationevents.InvoiceDueSoonV1
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != integrationevents.TopicInvoiceDueSoonV1 {
			continue
		}
		var ev integrationevents.InvoiceDueSoonV1
		require.NoError(t, json.Unmarshal(row.Message.Payload, &ev))
		if ev.TenantID().String() == tid.String() {
			seen = append(seen, ev)
		}
	}
	require.Len(t, seen, 1, "one alert for the tier, once")
	require.Equal(t, invID.String(), seen[0].InvoiceID)
	require.Equal(t, 1, seen[0].DaysToDue)

	// two days later it is overdue: a higher tier alerts at once
	at = time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC)
	n, err = scanner.ScanTenant(t.Context(), uuid.MustParse(tid.String()))
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

// Task 9 review n1: an opening bill of the old books is scanned like an invoice: due the next day it is
// alerted once as an opening (its own id, no invoice), and two days later once more as overdue.
func TestReceivableScan_AlertsAnOpeningBillOncePerTier(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid := tenancy.ID(uuid.NewString())
	ids := postOpenings(t, adapters.NewOpeningReceivableRepository(pool, tx), tid, uuid.NewString(), openingAt{"2027-01-01", 50_000})
	repo := adapters.NewReceivableScanRepository(pool, tx)
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	scanner := jobs.NewScanner(repo, adapters.NewPolicyReplicaRepository(pool, tx), slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return at })

	for want := range 2 {
		n, err := scanner.ScanTenant(t.Context(), uuid.MustParse(tid.String()))
		require.NoError(t, err)
		require.Equal(t, 1-want, n, "alerted once; the stamp makes the second scan of the day a no-op")
	}
	var soon []integrationevents.InvoiceDueSoonV1
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != integrationevents.TopicInvoiceDueSoonV1 {
			continue
		}
		var ev integrationevents.InvoiceDueSoonV1
		require.NoError(t, json.Unmarshal(row.Message.Payload, &ev))
		if ev.TenantID().String() == tid.String() {
			soon = append(soon, ev)
		}
	}
	require.Len(t, soon, 1)
	require.Equal(t, "opening", soon[0].DocumentKind)
	require.Equal(t, ids[0].String(), soon[0].OpeningReceivableID)
	require.Empty(t, soon[0].InvoiceID)
	require.Equal(t, int64(50_000), soon[0].OutstandingPaise)

	at = time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC)
	n, err := scanner.ScanTenant(t.Context(), uuid.MustParse(tid.String()))
	require.NoError(t, err)
	require.Equal(t, 1, n, "overdue is a higher tier: alerted at once")
}

// The due-alert scan reads the stored settlement (plan 2 Task 11): an opening credit covers no bill until it is applied.
// Opening bills of 600 and 800, both overdue, and an opening credit of 1,000: unapplied, the scan answers both bills
// whole; applied 600 + 400, the 600 is cleared and skipped (no row), the 800 answered at 400.
func TestReceivablesToAlert_SkipsWhatApplicationsCleared(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	ids := postOpenings(t, adapters.NewOpeningReceivableRepository(b.pool, b.tx), b.tid, lead,
		openingAt{"2026-04-01", 60_000}, openingAt{"2026-05-10", 80_000}, openingAt{"2026-02-01", -100_000})
	repo := adapters.NewReceivableScanRepository(b.pool, b.tx)
	owed := func() map[string]int64 {
		t.Helper()
		got, err := repo.ListCandidates(t.Context(), uuid.MustParse(b.tid.String()), date(t, "2026-06-20"), nil, 50)
		require.NoError(t, err)
		out := map[string]int64{}
		for _, c := range got {
			out[c.OpeningReceivableID] = c.OutstandingPaise
		}
		return out
	}
	require.Equal(t, map[string]int64{ids[0].String(): 60_000, ids[1].String(): 80_000}, owed(), "unapplied, the credit clears nothing")

	require.NoError(t, b.addApplications(lead, b.batch(lead, creditapplication.SourceOpening, ids[2].String(),
		creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: ids[0].String(), AmountPaise: 60_000},
		creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: ids[1].String(), AmountPaise: 40_000})))
	require.Equal(t, map[string]int64{ids[1].String(): 40_000}, owed(), "the cleared bill is not a candidate; the other at what is left")
}

// An invoice a cheque in hand already covers raises no reminder alert and is not on the Home's
// reminders: nobody is chased for money already handed over (RCV-M10).
func TestReceivableScan_AnInvoiceCoveredByAChequeInHandIsNotChased(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor) // due 2027-01-01
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	require.NoError(t, err)
	orders := adapters.NewOrderRepository(pool, tx)
	o, err := orders.GetByID(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	_, err = command.NewRecordChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), adapters.NewChequeRepository(pool, tx), orders, policy, time.Now, func() cheque.ID { return cheque.ID(uuid.NewString()) }).Handle(ctx, command.RecordChequeCommand{
		TenantID: tid, CustomerLeadID: o.CustomerLeadID().String(), Number: "600001", DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos",
		AmountPaise: inv.GrandTotalPaise(), ChequeDate: expiry.BusinessDay(time.Now(), 330).AddDate(0, 1, 0),
		Allocations: []command.AllocationInput{{OrderID: inv.OrderID().String(), AmountPaise: inv.GrandTotalPaise()}}, By: actor,
	})
	require.NoError(t, err)

	repo := adapters.NewReceivableScanRepository(pool, tx)
	at := time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC) // two days overdue
	n, err := jobs.NewScanner(repo, policy, slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return at }).ScanTenant(t.Context(), uuid.MustParse(tid.String()))
	require.NoError(t, err)
	require.Zero(t, n, "a PDC in hand covers it: no overdue alert")

	recv, err := adapters.NewHomeFacts(pool, tx).Receivables(ctx, tenancy.ID(tid.String()), homefacts.LeadRestriction{}, time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC), 5)
	require.NoError(t, err)
	require.Empty(t, recv.Oldest, "and it is not on the Home's reminders")
	require.Positive(t, recv.OverduePaise, "though it is still owed (the cheque is not money yet)")
}

// The candidate statement walks idx_orders_receivables_tenant_open_due in due-date order (no sort, no
// scan) under a custom and a generic plan, with realistic statistics (5 companies, 12,000 receivables each).
func TestReceivableScan_CandidatesUseTheDueDateIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, q := replicaOwner(t)
	// the seeded rows and pages go back: the Home's plan gates share the table
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one receivable
	tail := pgtest.Tail{Seed: "rs", From: 5, To: 5004, Each: 1, Like: pgtest.Company("rs", 0)}
	// and the opening entries (orders.opening_receivables), read by key for an opening row without a number: the
	// gate owns their statistics too. It once seeded none and passed only while that table had never been
	// analysed (the 10-page default made the key probe cheapest); after an earlier gate gave the table back
	// analysed and empty, a Seq Scan of no pages priced at 0 replaced the probe.
	require.NoError(t, q.OrdersIZSeedPlanGateInvoiceReceivables(ctx, ownerseed.OrdersIZSeedPlanGateInvoiceReceivablesParams{Seed: "rs", Companies: 5, N: 60000}))
	// Task 9 (review I1, preflight M4): the opening receivables of the old books are scanned too, 5,000 a
	// company over the same customers (one in ten an opening credit, one in ten paid); each row's outstanding is
	// the stored one (plan 2 Task 11: no read-side cover)
	require.NoError(t, q.OrdersIZSeedScanOpeningReceivables(ctx, ownerseed.OrdersIZSeedScanOpeningReceivablesParams{Seed: "rs", Companies: 5}))
	seedOpeningEntries(t, owner, "rs", 5)
	pgtest.SeedTail(t, owner, tail, "orders.receivables", "orders.opening_receivables") // and analysed
	tid := uuid.MustParse(pgtest.Company("rs", 1))

	st := pgtest.ShippedStatement(t, "sql/receivables_list.sql", "ListReceivablesToAlert")
	for _, tc := range []struct {
		name      string
		hasCursor bool
	}{{"first page", false}, {"next page", true}} {
		args := st.Args(t, nil, map[string]any{
			"tenant_id": tid.String(), "due_to": "2026-12-31", "has_cursor": tc.hasCursor,
			"cursor_due_on": "2026-06-01", "cursor_id": uuid.NewString(), "row_limit": 500,
		})
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := ordersPool(t).Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, dbtx, tenancy.ID(tid.String()))
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			// the walk and (lane OA round 1) the kind of an opening without a number, probed by the entry's key
			require.Equal(t, []string{"idx_orders_receivables_tenant_open_due", "opening_receivables_pkey"}, pgtest.IndexNames(got), "%s %s plan reads another index:\n%s", tc.name, mode, got)
			require.NotContains(t, got, `"Node Type": "Sort"`, "%s %s plan sorts instead of walking the index in order:\n%s", tc.name, mode, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans the table:\n%s", tc.name, mode, got)
		}
	}
}
