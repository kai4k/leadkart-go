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

	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// Alert kinds of the dedup ledger.
const (
	AlertKindOrderOverdue = "order_overdue"
	AlertKindBillDue      = "bill_due"
	// AlertKindJobWorkReturnDue is keyed soon:<due date> or overdue:<due date>: once each per challan.
	AlertKindJobWorkReturnDue = "job_work_return_due"
)

// DueSoonDays is how far ahead a bill coming due is announced.
const DueSoonDays = 7

// ReturnDueSoonDays is how far ahead job-work inputs due back are announced.
const ReturnDueSoonDays = 30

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

// DueChallan is an open job-work challan whose inputs are due back by the window's end (overdue included).
type DueChallan struct {
	ChallanID     uuid.UUID
	JobWorkerID   uuid.UUID
	JobWorkerName string
	Number        string
	ChallanDate   time.Time
	ReturnDueOn   time.Time
}

// DueScanRepo is the scan's read and emit port.
type DueScanRepo interface {
	// ListTenants lists the companies with an open order, an unpaid bill or an open job-work challan.
	ListTenants(ctx context.Context) ([]uuid.UUID, error)
	ListLateOrders(ctx context.Context, tenantID uuid.UUID, today time.Time) ([]LateOrder, error)
	ListDueBills(ctx context.Context, tenantID uuid.UUID, until time.Time) ([]DueBill, error)
	// ListChallansDueBack lists the open challans whose return is due by until, the oldest first.
	ListChallansDueBack(ctx context.Context, tenantID uuid.UUID, until time.Time) ([]DueChallan, error)
	// EmitIfNew writes the alert to the outbox unless (kind, subject, key) was already emitted; reports
	// whether it was.
	EmitIfNew(ctx context.Context, tenantID uuid.UUID, kind string, subjectID uuid.UUID, key string, evt integrationevents.Event) (bool, error)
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

// Scan raises one company's alerts: late orders and due bills once per business day each, job-work returns
// once when 30 days off and once when due.
func (s *Scanner) Scan(ctx context.Context, tid uuid.UUID) (int, error) {
	at := s.now().UTC()
	today := company.BusinessDay(at)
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
	returns, err := s.scanReturns(ctx, tid, today, at)
	return emitted + returns, err
}

// scanReturns announces the job-work challans due back. A challan first seen on or after its date is
// announced as overdue only.
func (s *Scanner) scanReturns(ctx context.Context, tid uuid.UUID, today, at time.Time) (int, error) {
	challans, err := s.repo.ListChallansDueBack(ctx, tid, today.AddDate(0, 0, ReturnDueSoonDays))
	if err != nil {
		return 0, fmt.Errorf("purchase due scan: tenant %s job work: %w", tid, err)
	}
	emitted := 0
	for _, c := range challans {
		overdue := !today.Before(c.ReturnDueOn)
		key := "soon:" + c.ReturnDueOn.Format(time.DateOnly)
		if overdue {
			key = "overdue:" + c.ReturnDueOn.Format(time.DateOnly)
		}
		evt := integrationevents.JobWorkReturnDueV1{ChallanID: c.ChallanID, TenantIDClaim: tid, JobWorkerID: c.JobWorkerID,
			JobWorkerName: c.JobWorkerName, Number: c.Number, ReturnDueOn: c.ReturnDueOn, Overdue: overdue, OccurredAtUTC: at}
		ok, err := s.repo.EmitIfNew(ctx, tid, AlertKindJobWorkReturnDue, c.ChallanID, key, evt)
		if err != nil {
			return emitted, fmt.Errorf("purchase due scan: emit %s: %w", c.ChallanID, err)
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
	loc := time.FixedZone("business", company.BusinessDayOffsetMinutes()*60)
	l := t.In(loc)
	next := time.Date(l.Year(), l.Month(), l.Day(), 0, 40, 0, 0, loc)
	if !next.After(l) {
		next = next.AddDate(0, 0, 1)
	}
	return next.UTC()
}
