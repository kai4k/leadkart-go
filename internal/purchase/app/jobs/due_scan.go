// Package jobs holds the Purchase background jobs: the daily scan of purchase orders past their expected
// date and of bills coming due or overdue (purchase-design.md "Events and jobs").
//
// The payables' due state needs no refresh: days past due and the ageing buckets are worked out at read
// time from due_on and the business day. The scan raises one alert per order or bill per business day
// (a dedup ledger in the same transaction as the outbox row), which Notifications turns into inbox
// notifications for the holders of the matching read permission.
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
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// Alert kinds of the dedup ledger.
const (
	AlertKindOrderOverdue = "order_overdue"
	AlertKindBillDue      = "bill_due"
)

// DueSoonDays is how far ahead a bill coming due is announced.
const DueSoonDays = 7

// LateOrder is a placed or part-received order past its expected date.
type LateOrder struct {
	OrderID      uuid.UUID
	SupplierID   uuid.UUID
	SupplierName string
	Number       string
	ExpectedOn   time.Time
}

// DueBill is a bill with money owed, due by the window's end (overdue included): a purchase bill (BillID)
// or an opening payable from the old books (OpeningPayableID, preflight M4; no LeadKart Number, its old
// number as InvoiceNo); exactly one id is set.
type DueBill struct {
	BillID           uuid.UUID
	OpeningPayableID uuid.UUID
	SupplierID       uuid.UUID
	SupplierName     string
	Number           string
	InvoiceNo        string
	DueOn            time.Time
	OutstandingPaise int64
	// OpeningKind and BillDate name an opening without a number (lane OA round 1): its kind (bill or
	// difference) and its bill date; empty otherwise.
	OpeningKind string
	BillDate    time.Time
	// SupplierOnAccountPaise is what stands to the company's credit with the supplier, not yet applied:
	// exactly the supplier balance's on_account_paise (lane OA round 1, review N-1): the alert names it as credit not yet applied.
	SupplierOnAccountPaise int64
}

// DueScanRepo is the scan's read and emit port.
type DueScanRepo interface {
	// ListTenants lists the companies with an open order or an unpaid bill.
	ListTenants(ctx context.Context) ([]uuid.UUID, error)
	ListLateOrders(ctx context.Context, tenantID uuid.UUID, today time.Time) ([]LateOrder, error)
	ListDueBills(ctx context.Context, tenantID uuid.UUID, until time.Time) ([]DueBill, error)
	// EmitIfNew writes the alert to the outbox unless (kind, subject, key) was already emitted; reports
	// whether it was.
	EmitIfNew(ctx context.Context, tenantID uuid.UUID, kind string, subjectID uuid.UUID, key string, evt integrationevents.Event) (bool, error)
}

// businessDayOffsetMinutes is the business day the scan judges dates on: the market default of the
// company policy (commercepolicy's defaults), the one source of that number.
func businessDayOffsetMinutes() int {
	return commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes
}

// Scanner raises the purchase alerts of one company.
type Scanner struct {
	repo DueScanRepo
	now  func() time.Time
}

// NewScanner wires the scanner; now is required.
func NewScanner(repo DueScanRepo, now func() time.Time) *Scanner {
	if now == nil {
		panic("purchase: now is required")
	}
	return &Scanner{repo: repo, now: now}
}

// Scan raises the late-order and due-bill alerts of one company, once per business day each.
func (s *Scanner) Scan(ctx context.Context, tid uuid.UUID) (int, error) {
	at := s.now().UTC()
	today := expiry.BusinessDay(at, businessDayOffsetMinutes())
	key := "day:" + today.Format(time.DateOnly)
	late, err := s.repo.ListLateOrders(ctx, tid, today)
	if err != nil {
		return 0, fmt.Errorf("purchase due scan: tenant %s orders: %w", tid, err)
	}
	emitted := 0
	for _, o := range late {
		evt := integrationevents.OrderOverdueV1{OrderID: o.OrderID, TenantIDClaim: tid, SupplierID: o.SupplierID, SupplierName: o.SupplierName,
			Number: o.Number, ExpectedOn: o.ExpectedOn, DaysLate: int(today.Sub(o.ExpectedOn).Hours() / 24), OccurredAtUTC: at}
		ok, err := s.repo.EmitIfNew(ctx, tid, AlertKindOrderOverdue, o.OrderID, key, evt)
		if err != nil {
			return emitted, fmt.Errorf("purchase due scan: emit %s: %w", o.OrderID, err)
		}
		if ok {
			emitted++
		}
	}
	bills, err := s.repo.ListDueBills(ctx, tid, today.AddDate(0, 0, DueSoonDays))
	if err != nil {
		return emitted, fmt.Errorf("purchase due scan: tenant %s bills: %w", tid, err)
	}
	for _, b := range bills {
		// the dedup ledger keys an opening payable by its own id under bill_due (ids never collide)
		subject, kind := b.BillID, integrationevents.PayableBill
		if b.OpeningPayableID != uuid.Nil {
			subject, kind = b.OpeningPayableID, integrationevents.PayableOpeningBill
		}
		evt := integrationevents.BillDueV1{Kind: kind, BillID: b.BillID, OpeningPayableID: b.OpeningPayableID, TenantIDClaim: tid, SupplierID: b.SupplierID, SupplierName: b.SupplierName,
			Number: b.Number, InvoiceNo: b.InvoiceNo, DueOn: b.DueOn, DaysPastDue: int(today.Sub(b.DueOn).Hours() / 24),
			OutstandingPaise: b.OutstandingPaise, OccurredAtUTC: at, OpeningKind: b.OpeningKind, BillDate: b.BillDate,
			SupplierOnAccountPaise: b.SupplierOnAccountPaise}
		ok, err := s.repo.EmitIfNew(ctx, tid, AlertKindBillDue, subject, key, evt)
		if err != nil {
			return emitted, fmt.Errorf("purchase due scan: emit %s %s: %w", kind, subject, err)
		}
		if ok {
			emitted++
		}
	}
	return emitted, nil
}

// DueScanJob is the daily job that raises the purchase alerts of every company.
//
// river:idempotent — the dedup ledger makes a re-run on the same business day a no-op.
type DueScanJob struct{}

// Kind returns the river-stable job kind. Never rename.
func (DueScanJob) Kind() string { return "purchase.due_scan" }

// DueScanWorker runs [DueScanJob].
type DueScanWorker struct {
	river.WorkerDefaults[DueScanJob]
	repo    DueScanRepo
	scanner *Scanner
	log     *slog.Logger
}

// NewDueScanWorker wires the worker.
func NewDueScanWorker(repo DueScanRepo, log *slog.Logger, now func() time.Time) *DueScanWorker {
	return &DueScanWorker{repo: repo, scanner: NewScanner(repo, now), log: log}
}

// Work scans every company; one company's failure is logged and does not stop the others.
func (w *DueScanWorker) Work(ctx context.Context, _ *river.Job[DueScanJob]) error {
	tenants, err := w.repo.ListTenants(ctx)
	if err != nil {
		return fmt.Errorf("purchase due scan: tenants: %w", err)
	}
	for _, tid := range tenants {
		n, err := w.scanner.Scan(ctx, tid)
		if err != nil {
			w.log.ErrorContext(ctx, "purchase due scan: tenant failed", "tenant_id", tid.String(), "err", err)
			continue
		}
		if n > 0 {
			w.log.InfoContext(ctx, "purchase due scan: alerts raised", "tenant_id", tid.String(), "count", n)
		}
	}
	return nil
}

// DuePeriodicJob schedules the scan daily at 00:40 at the market default offset, and at worker start
// (the ledger makes a re-run a no-op).
func DuePeriodicJob() *river.PeriodicJob {
	return river.NewPeriodicJob(dailySchedule{}, func() (river.JobArgs, *river.InsertOpts) { return DueScanJob{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true})
}

// dailySchedule fires at 00:40 on the market business day.
type dailySchedule struct{}

// Next returns the next 00:40 business-day time after t.
func (dailySchedule) Next(t time.Time) time.Time {
	loc := time.FixedZone("business", businessDayOffsetMinutes()*60)
	l := t.In(loc)
	next := time.Date(l.Year(), l.Month(), l.Day(), 0, 40, 0, 0, loc)
	if !next.After(l) {
		next = next.AddDate(0, 0, 1)
	}
	return next.UTC()
}
