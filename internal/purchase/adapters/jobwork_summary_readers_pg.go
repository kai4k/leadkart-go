package adapters

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
)

// ----- job work ------------------------------------------------------------------------------

// JobWorkReader is the [query.JobWorkReader] of the module.
type JobWorkReader struct{ *Reader }

var _ query.JobWorkReader = JobWorkReader{}

// ListPage lists job-work challans, newest first.
func (r JobWorkReader) ListPage(ctx context.Context, tenantID tenancy.ID, f query.ChallanFilter, p query.Page) (pagination.Page[query.ChallanRow], error) {
	sc, err := scopeOf(f.JobWorker, p.Search)
	if err != nil {
		return pagination.Page[query.ChallanRow]{}, err
	}
	return readKeyset(ctx, r.Reader, tenantID, f.Filtered(pagination.BindTenant(pagination.ListPurchaseJobWork, tenantID), p.Q), p, func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID) ([]query.ChallanRow, error) {
		rows, qerr := challanRows(ctx, q, sc, f, tid, at, id, limit(p))
		rows = ofSupplier(rows, sc.numberOf, func(x db.ListJobworkChallansPageRow) pgtype.UUID { return x.JobWorkerID })
		out := make([]query.ChallanRow, 0, len(rows))
		for _, x := range rows {
			out = append(out, query.ChallanRow{ID: idStr(x.ID), Number: x.NumberSeq, JobWorkerID: idStr(x.JobWorkerID), JobWorkerName: x.JobWorkerName,
				ChallanDate: pgconv.TimeFromPgDate(x.ChallanDate), State: x.State, ValuePaise: x.TotalValuePaise, CreatedAt: pgconv.TimeFromPg(x.CreatedAt)})
		}
		return out, qerr
	}, func(x query.ChallanRow) pagination.Cursor { return pagination.Cursor{SortValue: x.CreatedAt, ID: x.ID} })
}

// challanRows reads one page of challans through the statement of its scope: one job worker, or the job
// workers a search named, are walked a seek at a time (ListJobworkChallansPageOfSuppliers).
func challanRows(ctx context.Context, q *db.Queries, sc listScope, f query.ChallanFilter,
	tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID, n int32) ([]db.ListJobworkChallansPageRow, error) {
	switch {
	case sc.empty:
		return nil, nil
	case sc.suppliers != nil:
		got, err := q.ListJobworkChallansPageOfSuppliers(ctx, db.ListJobworkChallansPageOfSuppliersParams{SupplierIds: sc.suppliers, TenantID: tid,
			OpenOnly: f.OpenOnly, SentAfter: pgconv.PgDate(f.SentAfter), SentBy: pgconv.PgDate(f.SentBy), CursorCreatedAt: at, CursorID: id, RowLimit: n})
		return convertRows(got, func(x db.ListJobworkChallansPageOfSuppliersRow) db.ListJobworkChallansPageRow {
			return db.ListJobworkChallansPageRow(x)
		}), err
	default:
		return q.ListJobworkChallansPage(ctx, db.ListJobworkChallansPageParams{TenantID: tid, OpenOnly: f.OpenOnly, SentAfter: pgconv.PgDate(f.SentAfter), SentBy: pgconv.PgDate(f.SentBy), NumberSeq: sc.number,
			CursorCreatedAt: at, CursorID: id, RowLimit: n})
	}
}

// Balances reads what is with each job worker, per material.
func (r JobWorkReader) Balances(ctx context.Context, tenantID tenancy.ID, jobWorkerID string, n int) ([]query.BalanceRow, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	wid, err := optUUID(jobWorkerID)
	if err != nil {
		return nil, err
	}
	out := []query.BalanceRow{}
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.JobworkBalances(ctx, db.JobworkBalancesParams{TenantID: tid, JobWorkerID: wid, RowLimit: int32(n)}) //nolint:gosec // bounded by query.BalancesLimit
		for _, x := range rows {
			out = append(out, query.BalanceRow{JobWorkerID: idStr(x.JobWorkerID), JobWorkerName: x.JobWorkerName, MaterialID: idStr(x.MaterialID),
				Description: x.Description, UQC: x.Uqc, QtySent: x.QtySent, QtyReturned: x.QtyReturned, QtyConsumed: x.QtyConsumed,
				Balance: x.Balance, OldestChallanDate: dateOrNil(x.OldestChallanDate)})
		}
		return qerr
	})
	return out, err
}

// Itc04 builds the return of goods sent to and received from job workers for a period: table 4 (sent)
// and table 5A (received back), one row per challan line.
func (r JobWorkReader) Itc04(ctx context.Context, tenantID tenancy.ID, from, to time.Time, limit int) (query.Itc04, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return query.Itc04{}, err
	}
	out := query.Itc04{From: from, To: to, Sent: []query.Itc04Sent{}, Received: []query.Itc04Received{}}
	// one row more than the bound: a period that does not fit is refused, never cut
	probe := int32(limit + 1) //nolint:gosec // bounded by query.MaxItc04Rows
	err = r.readList(ctx, tenantID, func(q *db.Queries) error {
		sent, qerr := q.Itc04Sent(ctx, db.Itc04SentParams{TenantID: tid, FromDate: pgconv.PgDate(from), ToDate: pgconv.PgDate(to), RowLimit: probe})
		if qerr != nil {
			return qerr
		}
		for _, x := range sent {
			out.Sent = append(out.Sent, query.Itc04Sent{ChallanNo: docnumber.Format(docnumber.KindJobWork, x.NumberSeq), ChallanDate: pgconv.TimeFromPgDate(x.ChallanDate),
				GSTIN: derefText(x.JobWorkerGstin), StateCode: x.JobWorkerState, JobWorker: x.JobWorkerName, LineNo: int(x.LineNo), Description: x.Description,
				HSN: x.Hsn, UQC: x.Uqc, Qty: x.QtySent, ValuePaise: x.ValuePaise, GSTRateBps: int(x.GstRateBps), GoodsType: x.GoodsType})
		}
		back, qerr := q.Itc04ReceivedRows(ctx, db.Itc04ReceivedRowsParams{TenantID: tid, FromDate: pgconv.PgDate(from), ToDate: pgconv.PgDate(to), RowLimit: probe})
		for _, x := range back {
			out.Received = append(out.Received, query.Itc04Received{ChallanNo: docnumber.Format(docnumber.KindJobWork, x.NumberSeq), ChallanDate: pgconv.TimeFromPgDate(x.ChallanDate),
				GSTIN: derefText(x.JobWorkerGstin), StateCode: x.JobWorkerState, JobWorker: x.JobWorkerName, ReceiptNo: int(x.ReceiptNo),
				ReceivedOn: pgconv.TimeFromPg(x.ReceivedOn), ReceiptRef: x.ChallanRef, JobWorkerChallanDate: pgconv.TimeFromPg(x.JwChallanDate),
				NatureOfJobWork: x.NatureOfJobWork, LineNo: int(x.LineNo), Description: x.Description,
				HSN: x.Hsn, UQC: x.Uqc, QtyReturned: x.QtyReturned, QtyConsumed: x.QtyConsumed, QtyLost: x.QtyLost})
		}
		return qerr
	})
	if err == nil && (len(out.Sent) > limit || len(out.Received) > limit) {
		return query.Itc04{}, query.ErrTooManyRows
	}
	return out, err
}

// ----- summary -------------------------------------------------------------------------------

// SummaryReader is the [query.SummaryReader] of the module: the facts the Purchase landing and the Home
// widgets of the owner, the office and accounts are built from.
type SummaryReader struct {
	*Reader
	bills BillReader
}

// NewSummaryReader wires the summary reader.
func NewSummaryReader(r *Reader) SummaryReader { return SummaryReader{Reader: r, bills: BillReader{r}} }

var _ query.SummaryReader = SummaryReader{}

// Summary reads what waits to be received, billed and paid at the company's business day.
func (r SummaryReader) Summary(ctx context.Context, tenantID tenancy.ID, today, soon time.Time, rows int, sec query.SummarySections) (query.Summary, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return query.Summary{}, err
	}
	out := query.Summary{Sections: sec, Awaiting: []query.OrderRow{}, Due: []query.PayableRow{}}
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		if sec.Orders {
			if qerr := summaryOrders(ctx, q, tid, today, rows, &out); qerr != nil {
				return qerr
			}
		}
		var qerr error
		if sec.Billing {
			if out.ReceiptsToBill, qerr = q.ReceiptsToBillCount(ctx, tid); qerr != nil {
				return qerr
			}
			if out.BillsHeld, qerr = q.BillsHeldCount(ctx, tid); qerr != nil {
				return qerr
			}
		}
		if sec.Materials {
			if out.MaterialsBelowReorder, qerr = q.MaterialsBelowReorderCount(ctx, tid); qerr != nil {
				return qerr
			}
		}
		if !sec.Payables {
			return nil
		}
		due, qerr := q.DueBillRows(ctx, db.DueBillRowsParams{Today: pgconv.PgDate(today), TenantID: tid, Soon: pgconv.PgDate(soon), RowLimit: int32(rows)}) //nolint:gosec // bounded by query.SummaryRows
		for _, x := range due {
			out.Due = append(out.Due, query.PayableRow{Kind: x.Kind, ID: idStr(x.ID), Number: x.NumberSeq, SupplierID: idStr(x.SupplierID), SupplierName: x.SupplierName,
				InvoiceNo: x.InvoiceNo, BillDate: pgconv.TimeFromPgDate(x.BillDate), DueOn: pgconv.TimeFromPgDate(x.DueOn),
				Review: x.Review, TotalPaise: x.TotalPaise, OutstandingPaise: x.OutstandingPaise, DaysPastDue: int(x.DaysPastDue)})
		}
		return qerr
	})
	if err != nil {
		return query.Summary{}, err
	}
	if sec.Payables {
		if out.Ageing, err = r.bills.Ageing(ctx, tenantID, today); err != nil {
			return query.Summary{}, err
		}
	}
	return out, nil
}

// summaryOrders reads the orders awaiting goods: the counts and the first rows.
func summaryOrders(ctx context.Context, q *db.Queries, tid pgtype.UUID, today time.Time, rows int, out *query.Summary) error {
	counts, err := q.PurchaseOrderCounts(ctx, db.PurchaseOrderCountsParams{Today: pgconv.PgDate(today), TenantID: tid})
	if err != nil {
		return err
	}
	out.OrdersAwaiting, out.OrdersLate, out.OrdersDueToday = counts.Awaiting, counts.Late, counts.DueToday
	awaiting, err := q.AwaitingOrderRows(ctx, db.AwaitingOrderRowsParams{TenantID: tid, RowLimit: int32(rows)}) //nolint:gosec // bounded by query.SummaryRows
	if err != nil {
		return err
	}
	for _, x := range awaiting {
		out.Awaiting = append(out.Awaiting, query.OrderRow{ID: idStr(x.ID), Number: x.NumberSeq, SupplierID: idStr(x.SupplierID), SupplierName: x.SupplierName,
			State: x.State, ExpectedOn: dateOrNil(x.ExpectedOn), TotalPaise: x.TotalPaise, CreatedAt: pgconv.TimeFromPg(x.CreatedAt)})
	}
	return nil
}
