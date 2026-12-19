// Package jobs holds the Orders module river background workers (ADR 0010).
//
// ReceivableScanJob raises the invoice due-date alerts (design invoice-due-dates-design.md): for every
// open receivable (an invoice, or an opening receivable from the old books: preflight M4) that crossed a
// tier on the company's business day (due soon, due today, overdue, then every 7 days while overdue) it
// emits orders.invoice_due_soon.v1 or orders.invoice_overdue.v1.
// The dedup is on the receivable itself (the highest tier alerted and the day, migration 20261130040003):
// the stamp and the outbox event are written in ONE transaction, so an event is published exactly when
// its stamp is new, a re-run is a no-op and a river retry is safe. Notifications delivers the events.
//
// Boundary discipline (ADR 0047): the worker depends on the [ReceivableScanRepo] interface declared
// here (consumer-side); the pgx-backed implementation lives in internal/orders/adapters.
package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// JobTimeout is the per-job cap enforced via river's Timeout hook.
const JobTimeout = 10 * time.Minute

// pageSize is how many receivables one read takes; a company with a long overdue list is walked in pages.
const pageSize = 500

// AlertCandidate is an open receivable due on or before the scan's bound, with what the scan
// remembers of its last alert. InvoiceID (with its OrderID) or OpeningReceivableID names it: exactly one
// (preflight M4: the old books' open bills are reminded of like invoices).
type AlertCandidate struct {
	InvoiceID           string
	OrderID             string
	OpeningReceivableID string
	CustomerLeadID      string
	// InvoiceNumber is the invoice's number, or the opening's number in the old books (may be empty).
	InvoiceNumber string
	// OpeningKind and BillDate name an opening without a number (lane OA round 1): its kind (bill or
	// difference) and its bill date; empty otherwise.
	OpeningKind string
	BillDate    time.Time
	DueOn       time.Time
	// OutstandingPaise is what is still owed: the stored outstanding, net of the credit applied to it.
	OutstandingPaise int64
	// InChequesPaise is what cheques in hand or at the bank promise against it.
	InChequesPaise int64
	AlertedTier    receivable.Tier // empty = never alerted
	AlertedOn      *time.Time
}

// Document is the candidate's receivable key: its kind (query.DocumentInvoice or query.DocumentOpening)
// and its id.
func (c AlertCandidate) Document() (kind, id string) {
	if c.OpeningReceivableID != "" {
		return query.DocumentOpening, c.OpeningReceivableID
	}
	return query.DocumentInvoice, c.InvoiceID
}

// AlertCursor is the keyset position of a scan page: the last (due_on, document id) read.
type AlertCursor struct {
	DueOn      time.Time
	DocumentID string
}

// ReceivableScanRepo is the consumer-side port of the scan.
type ReceivableScanRepo interface {
	// ListTenants lists the tenants with something owed (the one cross-tenant read).
	ListTenants(ctx context.Context) ([]uuid.UUID, error)
	// ListCandidates returns open receivables due on or before dueTo, oldest due date first, after
	// the cursor (nil = from the start), at most limit.
	ListCandidates(ctx context.Context, tenantID uuid.UUID, dueTo time.Time, after *AlertCursor, limit int) ([]AlertCandidate, error)
	// EmitAndStamp writes the alert stamp (tier and business day) on the receivable (documentKind,
	// documentID) and the event to the outbox in ONE transaction.
	EmitAndStamp(ctx context.Context, tenantID uuid.UUID, documentKind, documentID string, tier receivable.Tier, today time.Time, event integrationevents.Event) error
}

// Scanner runs the scan for one tenant. The worker shares it with tests.
type Scanner struct {
	repo   ReceivableScanRepo
	policy query.PolicyReader
	log    *slog.Logger
	now    func() time.Time
}

// NewScanner wires the scanner.
func NewScanner(repo ReceivableScanRepo, policy query.PolicyReader, log *slog.Logger, now func() time.Time) *Scanner {
	if repo == nil || policy == nil || log == nil {
		panic("jobs: NewScanner repo, policy and log required")
	}
	if now == nil {
		panic("NewScanner requires a clock")
	}
	return &Scanner{repo: repo, policy: policy, log: log, now: now}
}

// ScanTenant raises the alerts of one tenant on its business day and returns how many it raised.
func (s *Scanner) ScanTenant(ctx context.Context, tid uuid.UUID) (int, error) {
	p, err := s.policy.ReadPolicy(ctx, tenant.ID(tid.String()))
	if err != nil {
		return 0, fmt.Errorf("receivable scan: tenant %s policy: %w", tid, err)
	}
	at := s.now().UTC()
	today := expiry.BusinessDay(at, p.Policy.Expiry.BusinessDayUTCOffsetMinutes)
	// policy-reads: credit.due_soon_days
	soon := p.Policy.Credit.DueSoonDays
	emitted := 0
	var after *AlertCursor
	for {
		page, err := s.repo.ListCandidates(ctx, tid, today.AddDate(0, 0, soon), after, pageSize)
		if err != nil {
			return emitted, fmt.Errorf("receivable scan: tenant %s rows: %w", tid, err)
		}
		for _, c := range page {
			ok, err := s.alert(ctx, tid, c, today, soon, at)
			if err != nil {
				return emitted, err
			}
			if ok {
				emitted++
			}
		}
		if len(page) < pageSize {
			return emitted, nil
		}
		last := page[len(page)-1]
		_, lastID := last.Document()
		after = &AlertCursor{DueOn: last.DueOn, DocumentID: lastID}
	}
}

func (s *Scanner) alert(ctx context.Context, tid uuid.UUID, c AlertCandidate, today time.Time, soon int, at time.Time) (bool, error) {
	if c.OutstandingPaise <= c.InChequesPaise {
		return false, nil // the cheques handed over cover it: nobody is chased (it alerts again if one bounces)
	}
	status := receivable.StatusOf(c.DueOn, c.OutstandingPaise, today, soon)
	tier, ok := receivable.TierOf(status)
	if !ok || !receivable.AlertDue(tier, c.AlertedTier, c.AlertedOn, today) {
		return false, nil
	}
	kind, docID := c.Document()
	var ev integrationevents.Event
	if tier == receivable.TierOverdue {
		ev = integrationevents.InvoiceOverdueV1{
			DocumentKind: kind, InvoiceID: c.InvoiceID, OrderID: c.OrderID, OpeningReceivableID: c.OpeningReceivableID, OpeningKind: c.OpeningKind, BillDate: c.BillDate, TenantIDClaim: tid, CustomerLeadID: c.CustomerLeadID, InvoiceNumber: c.InvoiceNumber,
			DueOn: c.DueOn, DaysPastDue: receivable.DaysPastDue(c.DueOn, today), OutstandingPaise: c.OutstandingPaise, ScannedAtUTC: at,
		}
	} else {
		ev = integrationevents.InvoiceDueSoonV1{
			DocumentKind: kind, InvoiceID: c.InvoiceID, OrderID: c.OrderID, OpeningReceivableID: c.OpeningReceivableID, OpeningKind: c.OpeningKind, BillDate: c.BillDate, TenantIDClaim: tid, CustomerLeadID: c.CustomerLeadID, InvoiceNumber: c.InvoiceNumber,
			DueOn: c.DueOn, DaysToDue: int(c.DueOn.Sub(today).Hours() / 24), OutstandingPaise: c.OutstandingPaise, ScannedAtUTC: at,
		}
	}
	if err := s.repo.EmitAndStamp(ctx, tid, kind, docID, tier, today, ev); err != nil {
		return false, fmt.Errorf("receivable scan: emit %s %s: %w", kind, docID, err)
	}
	return true, nil
}

// ----- ReceivableScanJob ------------------------------------------------------

// ReceivableScanJob is the periodic job that raises the receivable alerts of every tenant.
//
// river:idempotent — the alert stamp makes a re-run within a tier a no-op.
type ReceivableScanJob struct{}

// Kind returns the river-stable job kind. Never rename.
func (ReceivableScanJob) Kind() string { return "orders.receivable_scan" }

// ReceivableScanWorker runs [ReceivableScanJob].
type ReceivableScanWorker struct {
	river.WorkerDefaults[ReceivableScanJob]
	repo    ReceivableScanRepo
	scanner *Scanner
	log     *slog.Logger
}

// NewReceivableScanWorker wires the worker.
func NewReceivableScanWorker(repo ReceivableScanRepo, policy query.PolicyReader, log *slog.Logger, now func() time.Time) *ReceivableScanWorker {
	return &ReceivableScanWorker{repo: repo, scanner: NewScanner(repo, policy, log, now), log: log}
}

// Timeout enforces JobTimeout per river canon.
func (*ReceivableScanWorker) Timeout(*river.Job[ReceivableScanJob]) time.Duration { return JobTimeout }

// Work scans every tenant. One tenant failing is logged and the others still run; the job then fails
// so river retries (the stamp makes the retry cheap).
func (w *ReceivableScanWorker) Work(ctx context.Context, _ *river.Job[ReceivableScanJob]) error {
	tenants, err := w.repo.ListTenants(ctx)
	if err != nil {
		return fmt.Errorf("receivable scan: list tenants: %w", err)
	}
	total, failed := 0, 0
	for _, tid := range tenants {
		n, err := w.scanner.ScanTenant(ctx, tid)
		total += n
		if err != nil {
			failed++
			w.log.ErrorContext(ctx, "orders receivable scan failed for a tenant", "tenant_id", tid.String(), "err", err)
		}
	}
	w.log.InfoContext(ctx, "orders receivable scan complete", "tenants", len(tenants), "emitted", total, "failed", failed)
	if failed > 0 {
		return fmt.Errorf("receivable scan: %d of %d tenants failed", failed, len(tenants))
	}
	return nil
}

// ----- Schedule ---------------------------------------------------------------

// ScanSchedule runs the scan every day at 00:30 in the market default business-day offset (the
// offset comes from the embedded market data, never a constant here). A company on another offset
// still gets its own day: each tenant is scanned against ITS business day, and the stamp makes an
// extra run harmless.
type ScanSchedule struct{ OffsetMinutes int }

// Next returns the first 00:30 (at the offset) strictly after t.
func (s ScanSchedule) Next(t time.Time) time.Time {
	off := time.Duration(s.OffsetMinutes) * time.Minute
	local := t.UTC().Add(off)
	next := time.Date(local.Year(), local.Month(), local.Day(), 0, 30, 0, 0, time.UTC)
	if !next.After(local) {
		next = next.AddDate(0, 0, 1)
	}
	return next.Add(-off)
}

// ReceivableScanPeriodicJob is the registration of the scan: daily at 00:30 company time, and when
// the worker starts (river keeps no schedule across restarts; the stamp makes it idempotent).
func ReceivableScanPeriodicJob() *river.PeriodicJob {
	return river.NewPeriodicJob(
		ScanSchedule{OffsetMinutes: commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes},
		func() (river.JobArgs, *river.InsertOpts) { return ReceivableScanJob{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true},
	)
}
