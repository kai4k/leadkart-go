package jobs_test

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/jobs"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

type fakePolicy struct{ p commercepolicy.Policy }

func (f fakePolicy) ReadPolicy(context.Context, tenancy.ID) (commercepolicy.Versioned, error) {
	return commercepolicy.Versioned{Version: 1, Policy: f.p}, nil
}

// fakeRepo hands out its rows (oldest due date first, keyset on the cursor) and records every emission.
type fakeRepo struct {
	rows    []jobs.AlertCandidate
	emitted []integrationevents.Event
	tiers   map[string]receivable.Tier
	kinds   map[string]string
}

func (r *fakeRepo) ListTenants(context.Context) ([]uuid.UUID, error) { return nil, nil }

func (r *fakeRepo) ListCandidates(_ context.Context, _ uuid.UUID, dueTo time.Time, after *jobs.AlertCursor, limit int) ([]jobs.AlertCandidate, error) {
	var out []jobs.AlertCandidate
	for _, c := range r.rows {
		if c.DueOn.After(dueTo) {
			continue
		}
		_, id := c.Document()
		if after != nil && (c.DueOn.Before(after.DueOn) || (c.DueOn.Equal(after.DueOn) && id <= after.DocumentID)) {
			continue
		}
		out = append(out, c)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (r *fakeRepo) EmitAndStamp(_ context.Context, _ uuid.UUID, kind, documentID string, tier receivable.Tier, _ time.Time, ev integrationevents.Event) error {
	r.emitted = append(r.emitted, ev)
	if r.tiers == nil {
		r.tiers = map[string]receivable.Tier{}
	}
	r.tiers[documentID] = tier
	if r.kinds == nil {
		r.kinds = map[string]string{}
	}
	r.kinds[documentID] = kind
	return nil
}

func day(s string) time.Time {
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return d
}

func scanner(repo *fakeRepo, soon int, nowAt string) *jobs.Scanner {
	pol := commercepolicy.Default()
	pol.Credit.DueSoonDays = soon
	pol.Expiry.BusinessDayUTCOffsetMinutes = 0
	at, _ := time.Parse(time.RFC3339, nowAt)
	return jobs.NewScanner(repo, fakePolicy{pol}, slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return at })
}

func TestScanTenant_RaisesOneAlertPerTierCrossed(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	repo := &fakeRepo{rows: []jobs.AlertCandidate{
		{InvoiceID: "a", DueOn: day("2026-12-10"), OutstandingPaise: 100, CustomerLeadID: "l1", InvoiceNumber: "INV/1"}, // 10 days overdue
		{InvoiceID: "b", DueOn: day("2026-12-20"), OutstandingPaise: 100, CustomerLeadID: "l1", InvoiceNumber: "INV/2"}, // due today
		{InvoiceID: "c", DueOn: day("2026-12-22"), OutstandingPaise: 100, CustomerLeadID: "l1", InvoiceNumber: "INV/3"}, // due in 2 days
		{InvoiceID: "d", DueOn: day("2026-12-30"), OutstandingPaise: 100, CustomerLeadID: "l1", InvoiceNumber: "INV/4"}, // not due: beyond the window
		// overdue, but a PDC in hand covers it: nobody is chased (RCV-M10)
		{InvoiceID: "e", DueOn: day("2026-12-10"), OutstandingPaise: 100, InChequesPaise: 100, CustomerLeadID: "l1", InvoiceNumber: "INV/5"},
	}}
	s := scanner(repo, 3, "2026-12-20T09:00:00Z")

	n, err := s.ScanTenant(t.Context(), tid)
	require.NoError(t, err)
	require.Equal(t, 3, n)
	_, alertedE := repo.tiers["e"]
	require.False(t, alertedE, "covered by a cheque in hand")
	require.Equal(t, receivable.TierOverdue, repo.tiers["a"])
	require.Equal(t, receivable.TierDueToday, repo.tiers["b"])
	require.Equal(t, receivable.TierDueSoon, repo.tiers["c"])
	_, alertedD := repo.tiers["d"]
	require.False(t, alertedD)

	byInvoice := map[string]integrationevents.Event{}
	for _, ev := range repo.emitted {
		switch e := ev.(type) {
		case integrationevents.InvoiceOverdueV1:
			byInvoice[e.InvoiceID] = e
			require.Equal(t, 10, e.DaysPastDue)
			require.Equal(t, tid.String(), e.TenantID().String())
		case integrationevents.InvoiceDueSoonV1:
			byInvoice[e.InvoiceID] = e
		}
	}
	require.Equal(t, 0, byInvoice["b"].(integrationevents.InvoiceDueSoonV1).DaysToDue)
	require.Equal(t, 2, byInvoice["c"].(integrationevents.InvoiceDueSoonV1).DaysToDue)
}

// An opening receivable from the old books is reminded of like an invoice (preflight M4): its own event
// fields and its own stamp key; one its customer's opening credits clear (outstanding 0) is left alone.
func TestScanTenant_AlertsAnOpeningReceivable(t *testing.T) {
	t.Parallel()
	repo := &fakeRepo{rows: []jobs.AlertCandidate{
		{OpeningReceivableID: "o1", DueOn: day("2026-12-05"), OutstandingPaise: 400, CustomerLeadID: "l1", InvoiceNumber: "OLD-7"},
		{OpeningReceivableID: "o2", DueOn: day("2026-12-06"), OutstandingPaise: 0, CustomerLeadID: "l1", InvoiceNumber: "OLD-8"},
		{InvoiceID: "i1", OrderID: "ord1", DueOn: day("2026-12-21"), OutstandingPaise: 100, CustomerLeadID: "l1", InvoiceNumber: "INV/1"},
	}}
	n, err := scanner(repo, 3, "2026-12-20T09:00:00Z").ScanTenant(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Equal(t, 2, n)
	require.Equal(t, map[string]string{"o1": "opening", "i1": "invoice"}, repo.kinds)
	require.Equal(t, receivable.TierOverdue, repo.tiers["o1"])
	over := repo.emitted[0].(integrationevents.InvoiceOverdueV1)
	require.Equal(t, "opening", over.DocumentKind)
	require.Equal(t, "o1", over.OpeningReceivableID)
	require.Empty(t, over.InvoiceID)
	require.Empty(t, over.OrderID)
	require.Equal(t, "OLD-7", over.InvoiceNumber)
	require.Equal(t, int64(400), over.OutstandingPaise)
	soon := repo.emitted[1].(integrationevents.InvoiceDueSoonV1)
	require.Equal(t, "invoice", soon.DocumentKind)
	require.Equal(t, "i1", soon.InvoiceID)
	require.Empty(t, soon.OpeningReceivableID)
}

func TestScanTenant_IsIdempotentAndRepeatsWeeklyWhileOverdue(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	stamped := day("2026-12-13")
	repo := &fakeRepo{rows: []jobs.AlertCandidate{
		{InvoiceID: "a", DueOn: day("2026-12-01"), OutstandingPaise: 100, AlertedTier: receivable.TierOverdue, AlertedOn: &stamped},
		{InvoiceID: "b", DueOn: day("2026-12-01"), OutstandingPaise: 100, AlertedTier: receivable.TierOverdue, AlertedOn: ptr(day("2026-12-19"))},
		{InvoiceID: "c", DueOn: day("2026-12-24"), OutstandingPaise: 100, AlertedTier: receivable.TierDueSoon, AlertedOn: ptr(day("2026-12-20"))},
	}}
	s := scanner(repo, 5, "2026-12-20T09:00:00Z")
	n, err := s.ScanTenant(t.Context(), tid)
	require.NoError(t, err)
	require.Equal(t, 1, n, "only the receivable alerted seven days ago is alerted again")
	require.Equal(t, receivable.TierOverdue, repo.tiers["a"])
}

func TestScanTenant_PaidAndFarOffReceivablesAreLeftAlone(t *testing.T) {
	t.Parallel()
	repo := &fakeRepo{rows: []jobs.AlertCandidate{
		{InvoiceID: "paid", DueOn: day("2026-12-01"), OutstandingPaise: 0},
	}}
	n, err := scanner(repo, 3, "2026-12-20T09:00:00Z").ScanTenant(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Zero(t, n)
	require.Empty(t, repo.emitted)
}

func TestScanTenant_WalksEveryPage(t *testing.T) {
	t.Parallel()
	var rows []jobs.AlertCandidate
	for i := range 1200 {
		rows = append(rows, jobs.AlertCandidate{InvoiceID: uuid.NewString(), DueOn: day("2026-12-01").AddDate(0, 0, i%10), OutstandingPaise: 100})
	}
	// the fake needs (due_on, id) order for its keyset
	sortRows(rows)
	repo := &fakeRepo{rows: rows}
	n, err := scanner(repo, 3, "2026-12-20T09:00:00Z").ScanTenant(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Equal(t, 1200, n, "a long overdue list is walked in pages, none skipped or repeated")
}

func TestScanSchedule_Next(t *testing.T) {
	t.Parallel()
	s := jobs.ScanSchedule{OffsetMinutes: 330}
	// 00:30 IST is 19:00 UTC the day before
	require.Equal(t, time.Date(2026, 12, 20, 19, 0, 0, 0, time.UTC), s.Next(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)))
	require.Equal(t, time.Date(2026, 12, 21, 19, 0, 0, 0, time.UTC), s.Next(time.Date(2026, 12, 20, 19, 0, 0, 0, time.UTC)), "strictly after")
}

func ptr[T any](v T) *T { return &v }

// Lane OA round 1: an opening without a number carries its kind and its bill date, so the alert names a
// bill imported without its number by its date (never as the opening balance).
func TestScanTenant_AnOpeningWithoutANumberCarriesItsKindAndDate(t *testing.T) {
	t.Parallel()
	repo := &fakeRepo{rows: []jobs.AlertCandidate{
		{OpeningReceivableID: "o1", OpeningKind: "bill", BillDate: day("2026-10-01"), DueOn: day("2026-12-05"), OutstandingPaise: 400, CustomerLeadID: "l1"},
	}}
	n, err := scanner(repo, 3, "2026-12-20T09:00:00Z").ScanTenant(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	over := repo.emitted[0].(integrationevents.InvoiceOverdueV1)
	require.Equal(t, "bill", over.OpeningKind)
	require.Equal(t, day("2026-10-01"), over.BillDate)
}

// sortRows orders rows by (due date, invoice id), the order the scan's keyset reads.
func sortRows(rows []jobs.AlertCandidate) {
	slices.SortFunc(rows, func(a, b jobs.AlertCandidate) int {
		if c := a.DueOn.Compare(b.DueOn); c != 0 {
			return c
		}
		return strings.Compare(a.InvoiceID, b.InvoiceID)
	})
}
