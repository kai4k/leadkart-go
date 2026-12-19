package jobs_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/jobs"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

type fakeRepo struct {
	late      []jobs.LateOrder
	due       []jobs.DueBill
	ledger    map[string]bool
	emitted   []integrationevents.Event
	until     time.Time
	back      []jobs.DueChallan
	backUntil time.Time
}

func (f *fakeRepo) ListTenants(context.Context) ([]uuid.UUID, error) { return nil, nil }

func (f *fakeRepo) ListLateOrders(context.Context, uuid.UUID, time.Time) ([]jobs.LateOrder, error) {
	return f.late, nil
}

func (f *fakeRepo) ListDueBills(_ context.Context, _ uuid.UUID, until time.Time) ([]jobs.DueBill, error) {
	f.until = until
	return f.due, nil
}

func (f *fakeRepo) ListChallansDueBack(_ context.Context, _ uuid.UUID, until time.Time) ([]jobs.DueChallan, error) {
	f.backUntil = until
	return f.back, nil
}

func (f *fakeRepo) EmitIfNew(_ context.Context, _ uuid.UUID, kind string, subject uuid.UUID, key string, evt integrationevents.Event) (bool, error) {
	k := kind + subject.String() + key
	if f.ledger[k] {
		return false, nil
	}
	f.ledger[k] = true
	f.emitted = append(f.emitted, evt)
	return true, nil
}

// PUR-I22: the daily scan raises one alert per late order and per bill coming due, once a business day.
func TestScan_RaisesEachAlertOnceADay(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC) // 08:30 IST, business day 30 Nov
	repo := &fakeRepo{ledger: map[string]bool{},
		late: []jobs.LateOrder{{OrderID: uuid.New(), Number: "PO-0007", ExpectedOn: time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)}},
		due:  []jobs.DueBill{{BillID: uuid.New(), Number: "PB-0003", DueOn: time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC), OutstandingPaise: 5000}}}
	s := jobs.NewScanner(repo, func() time.Time { return now })
	n, err := s.Scan(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Equal(t, 2, n)
	require.Equal(t, 3, repo.emitted[0].(integrationevents.OrderOverdueV1).DaysLate)
	require.Equal(t, 2, repo.emitted[1].(integrationevents.BillDueV1).DaysPastDue)
	require.Equal(t, time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), repo.until, "bills due within a week are announced")

	n, err = s.Scan(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Zero(t, n, "a second run on the same business day raises nothing")
}

// Preflight M4: an opening payable from the old books is reminded of like a bill, keyed in the ledger by
// its own id; the event names it as such, with its old number and no LeadKart number.
func TestScan_RaisesTheDueAlertOfAnOpeningPayable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	opening := uuid.New()
	repo := &fakeRepo{ledger: map[string]bool{},
		due: []jobs.DueBill{{OpeningPayableID: opening, InvoiceNo: "OLD-7", DueOn: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), OutstandingPaise: 8000}}}
	s := jobs.NewScanner(repo, func() time.Time { return now })
	n, err := s.Scan(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	evt := repo.emitted[0].(integrationevents.BillDueV1)
	require.Equal(t, integrationevents.PayableOpeningBill, evt.Kind)
	require.Equal(t, opening, evt.OpeningPayableID)
	require.Equal(t, uuid.Nil, evt.BillID)
	require.Empty(t, evt.Number)
	require.Equal(t, "OLD-7", evt.InvoiceNo)
	require.Equal(t, 10, evt.DaysPastDue)
	require.True(t, repo.ledger[jobs.AlertKindBillDue+opening.String()+"day:2026-11-30"])

	n, err = s.Scan(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Zero(t, n, "once a business day")
}

// Lane OA round 1: an opening without a number carries its kind and bill date, and every due alert carries
// what the company paid the supplier on account in the old books and has not applied.
func TestScan_CarriesTheOpeningKindDateAndTheSuppliersMoneyOnAccount(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	billDate := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	repo := &fakeRepo{ledger: map[string]bool{},
		due: []jobs.DueBill{{OpeningPayableID: uuid.New(), OpeningKind: "bill", BillDate: billDate, DueOn: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
			OutstandingPaise: 8000, SupplierOnAccountPaise: 2500}}}
	n, err := jobs.NewScanner(repo, func() time.Time { return now }).Scan(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	evt := repo.emitted[0].(integrationevents.BillDueV1)
	require.Equal(t, "bill", evt.OpeningKind)
	require.Equal(t, billDate, evt.BillDate)
	require.Equal(t, int64(2500), evt.SupplierOnAccountPaise)
}

// Job-work inputs are due back a year after they left (CGST Act s.143): the scan announces a challan once
// 30 days before that date and once more when the date arrives, however often it runs.
func TestScan_JobWorkSoonThenOverdueOncePerKey(t *testing.T) {
	t.Parallel()
	due := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	challan := jobs.DueChallan{ChallanID: uuid.New(), JobWorkerID: uuid.New(), JobWorkerName: "Sai Labs", Number: "JW-0004",
		ChallanDate: due.AddDate(0, 0, -365), ReturnDueOn: due}
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC) // 30 days before due
	repo := &fakeRepo{ledger: map[string]bool{}, back: []jobs.DueChallan{challan}}
	s := jobs.NewScanner(repo, func() time.Time { return now })

	n, err := s.Scan(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, due, repo.backUntil, "challans due within 30 days are announced")
	evt := repo.emitted[0].(integrationevents.JobWorkReturnDueV1)
	require.Equal(t, challan.ChallanID, evt.ChallanID)
	require.Equal(t, challan.JobWorkerID, evt.JobWorkerID)
	require.Equal(t, "JW-0004", evt.Number)
	require.Equal(t, "Sai Labs", evt.JobWorkerName)
	require.Equal(t, due, evt.ReturnDueOn)
	require.False(t, evt.Overdue)
	require.True(t, repo.ledger[jobs.AlertKindJobWorkReturnDue+challan.ChallanID.String()+"soon:2026-12-30"])

	now = now.AddDate(0, 0, 1)
	n, err = s.Scan(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Zero(t, n, "once per challan, not once a day")

	now = time.Date(2026, 12, 30, 3, 0, 0, 0, time.UTC)
	n, err = s.Scan(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.True(t, repo.emitted[1].(integrationevents.JobWorkReturnDueV1).Overdue)
	require.True(t, repo.ledger[jobs.AlertKindJobWorkReturnDue+challan.ChallanID.String()+"overdue:2026-12-30"])

	now = now.AddDate(0, 0, 5)
	n, err = s.Scan(t.Context(), uuid.New())
	require.NoError(t, err)
	require.Zero(t, n)
}
