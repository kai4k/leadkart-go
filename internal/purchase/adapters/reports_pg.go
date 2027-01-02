package adapters

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
)

var _ query.PurchaseRegisterReader = (*Reader)(nil)

// billsAfter is where a walk in (bill_date, id, part) order resumes: a position is a row's day instant, and one
// inside a day (a debit note's, in a merged report) resumes after every bill of that day.
func billsAfter(f time.Time, at time.Time, id uuid.UUID, part int32) (pgtype.Date, pgtype.UUID, int32) {
	if at.IsZero() {
		return pgconv.PgDate(f), pgconv.PgUUID(uuid.Nil), -1
	}
	day := company.BusinessDay(at)
	if !at.Equal(expiry.DayStart(day, company.BusinessDayOffsetMinutes())) {
		return pgconv.PgDate(day), pgconv.PgUUID(uuid.Max), 0
	}
	return pgconv.PgDate(day), pgconv.PgUUID(id), part
}

// instantsAfter is the keyset of a source walked by instant: the period's start, or the row read last.
func instantsAfter(start time.Time, after query.PurchaseRegisterAfter) (pgtype.Timestamptz, pgtype.UUID, int32) {
	if after.At.IsZero() {
		return pgconv.PgRequiredTimestamp(start), pgconv.PgUUID(uuid.Nil), -1
	}
	return pgconv.PgRequiredTimestamp(after.At), pgconv.PgUUID(after.ID), int32(after.RateBps) //nolint:gosec // a GST slab
}

// registerArgs are the filters both register statements and their count bind.
func registerArgs(tid tenancy.ID, f query.PurchaseRegisterFilter) (tenant, supplier pgtype.UUID, rate *int32, err error) {
	if tenant, err = tenantUUID(tid); err != nil {
		return tenant, supplier, nil, err
	}
	if f.RateBps != nil {
		v := int32(*f.RateBps) //nolint:gosec // a GST slab, parsed at the edge
		rate = &v
	}
	supplier, err = optUUID(f.SupplierID)
	return tenant, supplier, rate, err
}

// PurchaseRegisterBills reads the bills of the range and the reversals of the bills cancelled in it, one row
// per bill and rate. The two come unsorted; the caller merges and cuts them.
func (r *Reader) PurchaseRegisterBills(ctx context.Context, tid tenancy.ID, f query.PurchaseRegisterFilter, after query.PurchaseRegisterAfter, limit int) ([]query.PurchaseRegisterRow, error) {
	tenant, supplier, rate, err := registerArgs(tid, f)
	if err != nil {
		return nil, err
	}
	p := db.ListPurchaseRegisterBillsParams{TenantID: tenant, DateTo: pgconv.PgDate(f.To), SupplierID: supplier,
		ItcEligible: f.ITC, RateBps: rate, RowLimit: int32(limit)} //nolint:gosec // bounded by the row cap
	p.AfterDate, p.AfterID, p.AfterRate = billsAfter(f.From, after.At, after.ID, int32(after.RateBps)) //nolint:gosec // a GST slab
	c := db.ListPurchaseRegisterCancellationsParams{TenantID: tenant, PeriodEnd: pgconv.PgRequiredTimestamp(f.End), SupplierID: supplier,
		ItcEligible: f.ITC, RateBps: rate, RowLimit: int32(limit)} //nolint:gosec // bounded by the row cap
	c.AfterAt, c.AfterID, c.AfterRate = instantsAfter(f.Start, after)
	var out []query.PurchaseRegisterRow
	err = r.readList(ctx, tid, func(q *db.Queries) error {
		rows, err := q.ListPurchaseRegisterBills(ctx, p)
		if err != nil {
			return err
		}
		out = make([]query.PurchaseRegisterRow, 0, len(rows))
		for _, v := range rows {
			day := pgconv.TimeFromPgDate(v.BillDate)
			row := query.PurchaseRegisterRow{
				Kind: query.RegisterBill, ID: idStr(v.ID), Number: docnumber.Format(docnumber.KindBill, v.NumberSeq),
				SupplierID: idStr(v.SupplierID), SupplierName: v.SupplierName, GSTIN: v.SupplierGstin, SupplierState: v.SupplierState,
				InvoiceNo: v.InvoiceNo, At: expiry.DayStart(day, company.BusinessDayOffsetMinutes()), Date: day, RateBps: int(v.RateBps),
				TaxablePaise: v.TaxablePaise, CGSTPaise: v.CgstPaise, SGSTPaise: v.SgstPaise, IGSTPaise: v.IgstPaise,
				TaxPaise: v.CgstPaise + v.SgstPaise + v.IgstPaise, ITCEligible: v.ItcEligible, Held: v.Held,
			}
			if v.ItcEligible && !v.Held {
				row.ITCPaise = row.TaxPaise
			}
			if v.FirstRow {
				row.TCSPaise = v.TcsPaise
			}
			out = append(out, row)
		}
		cancelled, err := q.ListPurchaseRegisterCancellations(ctx, c)
		if err != nil {
			return err
		}
		for _, v := range cancelled {
			at := v.CancelledAt.Time
			row := query.PurchaseRegisterRow{
				Kind: query.RegisterBillCancellation, ID: idStr(v.ID), Number: docnumber.Format(docnumber.KindBill, v.NumberSeq),
				SupplierID: idStr(v.SupplierID), SupplierName: v.SupplierName, GSTIN: v.SupplierGstin, SupplierState: v.SupplierState,
				InvoiceNo: v.InvoiceNo, At: at, Date: company.BusinessDay(at), RateBps: int(v.RateBps),
				TaxablePaise: -v.TaxablePaise, CGSTPaise: -v.CgstPaise, SGSTPaise: -v.SgstPaise, IGSTPaise: -v.IgstPaise,
				TaxPaise: -(v.CgstPaise + v.SgstPaise + v.IgstPaise), ITCEligible: v.ItcEligible, Held: v.Held,
			}
			if v.ItcEligible && !v.Held {
				row.ITCPaise = row.TaxPaise
				row.ITCCGSTPaise, row.ITCSGSTPaise, row.ITCIGSTPaise = row.CGSTPaise, row.SGSTPaise, row.IGSTPaise
			}
			if v.FirstRow {
				row.TCSPaise = -v.TcsPaise
			}
			out = append(out, row)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("purchase reader: register bills: %w", err)
	}
	return out, nil
}

// PurchaseRegisterNotes reads the debit notes raised in the range, one row per note and rate, negative, and the
// reversals of the notes cancelled in it, positive.
func (r *Reader) PurchaseRegisterNotes(ctx context.Context, tid tenancy.ID, f query.PurchaseRegisterFilter, after query.PurchaseRegisterAfter, limit int) ([]query.PurchaseRegisterRow, error) {
	tenant, supplier, rate, err := registerArgs(tid, f)
	if err != nil {
		return nil, err
	}
	p := db.ListPurchaseRegisterNotesParams{TenantID: tenant, DateTo: pgconv.PgDate(f.To), SupplierID: supplier,
		ItcEligible: f.ITC, RateBps: rate, RowLimit: int32(limit)} //nolint:gosec // bounded by the row cap
	p.AfterDate, p.AfterID, p.AfterRate = billsAfter(f.From, after.At, after.ID, int32(after.RateBps)) //nolint:gosec // a GST slab
	c := db.ListPurchaseRegisterNoteCancellationsParams{TenantID: tenant, PeriodEnd: pgconv.PgRequiredTimestamp(f.End), SupplierID: supplier,
		ItcEligible: f.ITC, RateBps: rate, RowLimit: int32(limit)} //nolint:gosec // bounded by the row cap
	c.AfterAt, c.AfterID, c.AfterRate = instantsAfter(f.Start, after)
	var out []query.PurchaseRegisterRow
	err = r.readList(ctx, tid, func(q *db.Queries) error {
		rows, err := q.ListPurchaseRegisterNotes(ctx, p)
		if err != nil {
			return err
		}
		cancelled, err := q.ListPurchaseRegisterNoteCancellations(ctx, c)
		if err != nil {
			return err
		}
		out = make([]query.PurchaseRegisterRow, 0, len(rows)+len(cancelled))
		for _, v := range rows {
			day := pgconv.TimeFromPgDate(v.CreditDate)
			out = append(out, noteRow(v, expiry.DayStart(day, company.BusinessDayOffsetMinutes())))
		}
		for _, v := range cancelled {
			row := noteRow(db.ListPurchaseRegisterNotesRow{ID: v.ID, NumberSeq: v.NumberSeq, SupplierID: v.SupplierID, SupplierName: v.SupplierName,
				SupplierGstin: v.SupplierGstin, SupplierState: v.SupplierState, InvoiceNo: v.InvoiceNo, ItcEligible: v.ItcEligible, RateBps: v.RateBps,
				TaxablePaise: -v.TaxablePaise, CgstPaise: -v.CgstPaise, SgstPaise: -v.SgstPaise, IgstPaise: -v.IgstPaise,
				ItcCgstPaise: -v.ItcCgstPaise, ItcSgstPaise: -v.ItcSgstPaise, ItcIgstPaise: -v.ItcIgstPaise}, v.CancelledAt.Time)
			row.Kind = query.RegisterDebitNoteCancellation
			out = append(out, row)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("purchase reader: register debit notes: %w", err)
	}
	return out, nil
}

// noteRow is a debit note's line of the register: it takes money back, so negative.
func noteRow(v db.ListPurchaseRegisterNotesRow, at time.Time) query.PurchaseRegisterRow {
	return query.PurchaseRegisterRow{
		Kind: query.RegisterDebitNote, ID: idStr(v.ID), Number: docnumber.Format(docnumber.KindDebitNote, v.NumberSeq),
		SupplierID: idStr(v.SupplierID), SupplierName: v.SupplierName, GSTIN: v.SupplierGstin, SupplierState: v.SupplierState,
		InvoiceNo: v.InvoiceNo, At: at, Date: company.BusinessDay(at), RateBps: int(v.RateBps),
		TaxablePaise: -v.TaxablePaise, CGSTPaise: -v.CgstPaise, SGSTPaise: -v.SgstPaise, IGSTPaise: -v.IgstPaise,
		TaxPaise: -(v.CgstPaise + v.SgstPaise + v.IgstPaise), ITCEligible: v.ItcEligible,
		ITCCGSTPaise: -v.ItcCgstPaise, ITCSGSTPaise: -v.ItcSgstPaise, ITCIGSTPaise: -v.ItcIgstPaise,
		ITCPaise: -(v.ItcCgstPaise + v.ItcSgstPaise + v.ItcIgstPaise),
	}
}

// CountPurchaseRegister is the register's row count, each source read no further than limit.
func (r *Reader) CountPurchaseRegister(ctx context.Context, tid tenancy.ID, f query.PurchaseRegisterFilter, bills, notes bool, limit int) (int, error) {
	tenant, supplier, rate, err := registerArgs(tid, f)
	if err != nil {
		return 0, err
	}
	var n int
	err = r.readList(ctx, tid, func(q *db.Queries) error {
		total, err := q.CountPurchaseRegisterCapped(ctx, db.CountPurchaseRegisterCappedParams{
			TenantID: tenant, WithBills: bills, WithNotes: notes,
			DateFrom: pgconv.PgDate(f.From), DateTo: pgconv.PgDate(f.To),
			PeriodStart: pgconv.PgRequiredTimestamp(f.Start), PeriodEnd: pgconv.PgRequiredTimestamp(f.End),
			SupplierID: supplier, ItcEligible: f.ITC, RateBps: rate, RowCap: int32(limit), //nolint:gosec // bounded by the row cap
		})
		n = int(total)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("purchase reader: register count: %w", err)
	}
	return n, nil
}

var _ query.PurchaseLinesReader = (*Reader)(nil)

// PurchaseLines reads the lines of the range's live bills.
func (r *Reader) PurchaseLines(ctx context.Context, q query.PurchaseLinesQuery, limit int) ([]query.PurchaseLineRow, error) {
	tenant, supplier, _, err := registerArgs(q.TenantID, query.PurchaseRegisterFilter{SupplierID: q.SupplierID})
	if err != nil {
		return nil, err
	}
	p := db.ListPurchaseLinesParams{TenantID: tenant, DateTo: pgconv.PgDate(q.Period.To), SupplierID: supplier,
		ItemKind: q.ItemKind, RowLimit: int32(limit)} //nolint:gosec // bounded by the row cap
	p.AfterDate, p.AfterID, p.AfterLine = billsAfter(q.Period.From, q.After.At, q.After.ID, int32(q.After.Line)) //nolint:gosec // a line number
	var out []query.PurchaseLineRow
	err = r.readList(ctx, q.TenantID, func(dbq *db.Queries) error {
		rows, err := dbq.ListPurchaseLines(ctx, p)
		if err != nil {
			return err
		}
		out = make([]query.PurchaseLineRow, 0, len(rows))
		for _, v := range rows {
			day := pgconv.TimeFromPgDate(v.BillDate)
			// the receipt line's JSON omits a date it does not have, which parses to the zero time
			mfg, _ := time.Parse(time.RFC3339, v.MfgDate)
			exp, _ := time.Parse(time.RFC3339, v.ExpiryDate)
			out = append(out, query.PurchaseLineRow{
				BillID: idStr(v.ID), SupplierName: v.SupplierName, DrugLicence: v.DrugLicence, InvoiceNo: v.InvoiceNo,
				At: expiry.DayStart(day, company.BusinessDayOffsetMinutes()), Date: day, Line: int(v.LineNo),
				Item: v.Description, HSN: v.Hsn, Batch: v.BatchNumber, Mfg: mfg, Expiry: exp, Qty: v.Qty, FreeQty: v.FreeQty,
				RatePaise: v.RatePaise, TaxablePaise: v.TaxablePaise, TaxPaise: v.TaxPaise,
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("purchase reader: purchase lines: %w", err)
	}
	return out, nil
}

// CountPurchaseLines is the number of lines, read no further than limit.
func (r *Reader) CountPurchaseLines(ctx context.Context, q query.PurchaseLinesQuery, limit int) (int, error) {
	tenant, supplier, _, err := registerArgs(q.TenantID, query.PurchaseRegisterFilter{SupplierID: q.SupplierID})
	if err != nil {
		return 0, err
	}
	var n int
	err = r.readList(ctx, q.TenantID, func(dbq *db.Queries) error {
		total, err := dbq.CountPurchaseLinesCapped(ctx, db.CountPurchaseLinesCappedParams{
			TenantID: tenant, DateFrom: pgconv.PgDate(q.Period.From), DateTo: pgconv.PgDate(q.Period.To),
			SupplierID: supplier, ItemKind: q.ItemKind, RowCap: int32(limit), //nolint:gosec // bounded by the row cap
		})
		n = int(total)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("purchase reader: purchase lines count: %w", err)
	}
	return n, nil
}

var _ query.MSMEOutstandingReader = (*Reader)(nil)

// MSMEOutstanding reads the unpaid bills of micro and small suppliers.
func (r *Reader) MSMEOutstanding(ctx context.Context, tid tenancy.ID, f query.MSMEOutstandingFilter, limit int) ([]query.MSMEOutstandingRow, error) {
	tenant, err := tenantUUID(tid)
	if err != nil {
		return nil, err
	}
	supplier, err := optUUID(f.SupplierID)
	if err != nil {
		return nil, err
	}
	params := db.ListMSMEOutstandingParams{TenantID: tenant, DateTo: pgconv.PgDate(f.To), SupplierID: supplier,
		Category: f.Category, RowLimit: int32(min(limit, math.MaxInt32))} //nolint:gosec // clamped
	if !f.DueBefore.IsZero() {
		params.DueBefore = pgconv.PgDate(f.DueBefore)
	}
	var out []query.MSMEOutstandingRow
	err = r.readList(ctx, tid, func(q *db.Queries) error {
		rows, err := q.ListMSMEOutstanding(ctx, params)
		if err != nil {
			return err
		}
		out = make([]query.MSMEOutstandingRow, 0, len(rows))
		for _, v := range rows {
			number := v.Number
			if v.Kind == query.RegisterBill {
				number = docnumber.Format(docnumber.KindBill, v.NumberSeq)
			}
			out = append(out, query.MSMEOutstandingRow{
				ID: idStr(v.ID), Kind: v.Kind, SupplierID: idStr(v.SupplierID), SupplierName: v.SupplierName,
				Category: v.MsmeCategory, Udyam: v.MsmeUdyam, Number: number,
				BillDate: pgconv.TimeFromPgDate(v.BillDate), AgreedDue: pgconv.TimeFromPgDate(v.DueOn),
				MSMEDue: pgconv.TimeFromPgDate(v.MsmeDue), OutstandingPaise: v.OutstandingPaise,
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("purchase reader: msme outstanding: %w", err)
	}
	return out, nil
}
