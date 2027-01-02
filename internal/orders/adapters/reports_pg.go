package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
)

// ReportReader reads the register and return sources (sql/orders_reports.sql).
type ReportReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReportReader wires the reader.
func NewReportReader(pool *pgxpool.Pool, tx *pg.Transactor) *ReportReader {
	return &ReportReader{tx: tx, q: db.New(pool)}
}

var (
	_ query.SalesRegisterReader = (*ReportReader)(nil)
	_ query.Gstr1Reader         = (*ReportReader)(nil)
)

func registerParams(tid tenancy.ID, f query.SalesRegisterFilter, after query.RegisterAfter, limit int) (db.ListSalesRegisterInvoicesParams, error) {
	p := db.ListSalesRegisterInvoicesParams{
		PeriodStart: pgconv.PgRequiredTimestamp(f.Start), PeriodEnd: pgconv.PgRequiredTimestamp(f.End),
		AfterAt: pgconv.PgRequiredTimestamp(after.At), RestrictLeads: f.RestrictLeads, Registered: f.Registered,
		RowLimit: int32(limit), //nolint:gosec // at most a report's rows + 2
	}
	p.AfterID = pgconv.PgUUID(after.ID)
	var err error
	if p.TenantID, err = pgconv.ParseUUID("tenant id", tid.String()); err != nil {
		return p, err
	}
	if p.LeadIds, err = pgconv.ParseUUIDs("scoped lead id", f.LeadIDs); err != nil {
		return p, err
	}
	if f.CustomerID != "" {
		if p.CustomerLeadID, err = pgconv.ParseUUID("customer id", f.CustomerID); err != nil {
			return p, err
		}
	}
	if f.SellerID != "" {
		if p.SellerID, err = pgconv.ParseUUID("seller id", f.SellerID); err != nil {
			return p, err
		}
	}
	if f.PlaceOfSupply != "" {
		p.PlaceOfSupply = &f.PlaceOfSupply
	}
	return p, nil
}

// SalesRegisterInvoices satisfies [query.SalesRegisterReader].
func (r *ReportReader) SalesRegisterInvoices(ctx context.Context, tid tenancy.ID, f query.SalesRegisterFilter, after query.RegisterAfter, limit int) ([]query.SalesRegisterRow, error) {
	p, err := registerParams(tid, f, after, limit)
	if err != nil {
		return nil, fmt.Errorf("orders sales register: %w", err)
	}
	var rows []db.ListSalesRegisterInvoicesRow
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tid, func(ctx context.Context, tx pgx.Tx) error {
		rows, err = r.q.WithTx(tx).ListSalesRegisterInvoices(ctx, p)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("orders sales register: invoices: %w", err)
	}
	out := make([]query.SalesRegisterRow, len(rows))
	for i, v := range rows {
		out[i] = query.SalesRegisterRow{
			Kind: query.RegisterInvoice, ID: stringFromPgUUID(v.ID), OrderID: stringFromPgUUID(v.OrderID), Number: v.NumberDisplay,
			IssuedAt: v.IssuedAt.Time, CustomerLeadID: stringFromPgUUID(v.CustomerLeadID), CustomerName: v.BuyerName,
			GSTIN: v.BuyerGstin, PlaceOfSupply: v.PlaceOfSupply, SellerID: stringFromPgUUID(v.SellerMembershipID),
			TaxablePaise: v.SubtotalPaise, CGSTPaise: v.CgstPaise, SGSTPaise: v.SgstPaise, IGSTPaise: v.IgstPaise,
			RoundOffPaise: v.RoundOffPaise, TotalPaise: v.GrandTotalPaise,
		}
	}
	return out, nil
}

// SalesRegisterNotes satisfies [query.SalesRegisterReader]; a note's money is negated.
func (r *ReportReader) SalesRegisterNotes(ctx context.Context, tid tenancy.ID, f query.SalesRegisterFilter, after query.RegisterAfter, limit int) ([]query.SalesRegisterRow, error) {
	p, err := registerParams(tid, f, after, limit)
	if err != nil {
		return nil, fmt.Errorf("orders sales register: %w", err)
	}
	var rows []db.ListSalesRegisterNotesRow
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tid, func(ctx context.Context, tx pgx.Tx) error {
		rows, err = r.q.WithTx(tx).ListSalesRegisterNotes(ctx, db.ListSalesRegisterNotesParams(p))
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("orders sales register: notes: %w", err)
	}
	out := make([]query.SalesRegisterRow, len(rows))
	for i, v := range rows {
		out[i] = query.SalesRegisterRow{
			Kind: v.NumberKind, ID: stringFromPgUUID(v.ID), OrderID: stringFromPgUUID(v.OrderID), Number: v.NumberDisplay,
			IssuedAt: v.IssuedAt.Time, CustomerLeadID: stringFromPgUUID(v.CustomerLeadID), CustomerName: v.BuyerName,
			GSTIN: v.BuyerGstin, PlaceOfSupply: v.PlaceOfSupply, SellerID: stringFromPgUUID(v.SellerMembershipID),
			TaxablePaise: -v.TaxableValuePaise, CGSTPaise: -v.CgstPaise, SGSTPaise: -v.SgstPaise, IGSTPaise: -v.IgstPaise,
			RoundOffPaise: -v.RoundOffPaise, TotalPaise: -v.AmountPaise,
		}
	}
	return out, nil
}

// CountSalesRegister satisfies [query.SalesRegisterReader].
func (r *ReportReader) CountSalesRegister(ctx context.Context, tid tenancy.ID, f query.SalesRegisterFilter, invoices, notes bool, limit int) (int, error) {
	p, err := registerParams(tid, f, query.RegisterAfter{}, limit)
	if err != nil {
		return 0, fmt.Errorf("orders sales register: %w", err)
	}
	var n int32
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tid, func(ctx context.Context, tx pgx.Tx) error {
		n, err = r.q.WithTx(tx).CountSalesRegisterCapped(ctx, db.CountSalesRegisterCappedParams{
			WithInvoices: invoices, WithNotes: notes, TenantID: p.TenantID, PeriodStart: p.PeriodStart, PeriodEnd: p.PeriodEnd,
			RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, CustomerLeadID: p.CustomerLeadID, SellerID: p.SellerID,
			PlaceOfSupply: p.PlaceOfSupply, Registered: p.Registered, RowCap: p.RowLimit,
		})
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("orders sales register: count: %w", err)
	}
	return int(n), nil
}

func gstParams(tid tenancy.ID, start, end time.Time, limit int) (db.ListGSTInvoiceLinesParams, error) {
	p := db.ListGSTInvoiceLinesParams{
		PeriodStart: pgconv.PgRequiredTimestamp(start), PeriodEnd: pgconv.PgRequiredTimestamp(end),
		RowLimit: int32(limit), //nolint:gosec // at most a return's source lines + 1
	}
	var err error
	p.TenantID, err = pgconv.ParseUUID("tenant id", tid.String())
	return p, err
}

// GSTSellerGSTINs satisfies [query.Gstr1Reader].
func (r *ReportReader) GSTSellerGSTINs(ctx context.Context, tid tenancy.ID, start, end time.Time) ([]string, error) {
	p, err := gstParams(tid, start, end, 0)
	if err != nil {
		return nil, fmt.Errorf("orders gst: %w", err)
	}
	var out []string
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tid, func(ctx context.Context, tx pgx.Tx) error {
		out, err = r.q.WithTx(tx).ListGSTSellerGSTINs(ctx, db.ListGSTSellerGSTINsParams{TenantID: p.TenantID, PeriodStart: p.PeriodStart, PeriodEnd: p.PeriodEnd})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("orders gst: seller GSTINs: %w", err)
	}
	return out, nil
}

// Gstr1Source satisfies [query.Gstr1Reader].
func (r *ReportReader) Gstr1Source(ctx context.Context, tid tenancy.ID, start, end time.Time, limit int) (query.Gstr1Source, error) {
	p, err := gstParams(tid, start, end, limit)
	if err != nil {
		return query.Gstr1Source{}, fmt.Errorf("orders gst: %w", err)
	}
	var (
		invoices []db.ListGSTInvoiceLinesRow
		notes    []db.ListGSTNoteLinesRow
		series   []db.ListDocSeriesRow
	)
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tid, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if invoices, err = q.ListGSTInvoiceLines(ctx, p); err != nil {
			return fmt.Errorf("invoice lines: %w", err)
		}
		if notes, err = q.ListGSTNoteLines(ctx, db.ListGSTNoteLinesParams(p)); err != nil {
			return fmt.Errorf("note lines: %w", err)
		}
		if series, err = q.ListDocSeries(ctx, db.ListDocSeriesParams{TenantID: p.TenantID, PeriodStart: p.PeriodStart, PeriodEnd: p.PeriodEnd}); err != nil {
			return fmt.Errorf("document series: %w", err)
		}
		return nil
	})
	if err != nil {
		return query.Gstr1Source{}, fmt.Errorf("orders gst: %w", err)
	}
	out := query.Gstr1Source{
		Invoices: make([]query.GSTInvoiceLine, len(invoices)),
		Notes:    make([]query.GSTNoteLine, len(notes)),
		Series:   make([]query.DocSeries, len(series)),
	}
	for i, v := range invoices {
		out.Invoices[i] = query.GSTInvoiceLine{
			InvoiceID: stringFromPgUUID(v.ID), Number: v.NumberDisplay, Day: v.IssuedAt.Time, BuyerGSTIN: v.BuyerGstin,
			BuyerName: v.BuyerName, PlaceOfSupply: v.PlaceOfSupply, CompanyState: v.CompanyStateCode,
			InvoiceValuePaise: v.GrandTotalPaise, HSN: v.Hsn, UQC: v.Uqc, Quantity: v.Quantity, RateBps: int(v.RateBps),
			TaxablePaise: v.TaxablePaise, CGSTPaise: v.CgstPaise, SGSTPaise: v.SgstPaise, IGSTPaise: v.IgstPaise,
		}
	}
	for i, v := range notes {
		out.Notes[i] = query.GSTNoteLine{
			NoteID: stringFromPgUUID(v.ID), Number: v.NumberDisplay, Day: v.IssuedAt.Time, OriginalNumber: v.OriginalNumber,
			InvoiceDay: v.InvoiceIssuedAt.Time, InvoiceValuePaise: v.GrandTotalPaise, BuyerGSTIN: v.BuyerGstin,
			BuyerName: v.BuyerName, PlaceOfSupply: v.PlaceOfSupply, CompanyState: v.CompanyStateCode,
			NoteValuePaise: v.AmountPaise, HSN: v.Hsn, UQC: invoice.UQCPacks, Quantity: v.Units, RateBps: int(v.RateBps),
			TaxablePaise: v.TaxablePaise, CGSTPaise: v.CgstPaise, SGSTPaise: v.SgstPaise, IGSTPaise: v.IgstPaise,
			Debit: v.Debit,
		}
	}
	for i, v := range series {
		nature := "Credit Note"
		switch v.NumberKind {
		case query.RegisterInvoice:
			nature = "Invoices for outward supply"
		case invoicenumber.KindDebitNote.String():
			nature = "Debit Note"
		}
		out.Series[i] = query.DocSeries{Nature: nature, FY: v.NumberFinancialYear, From: v.FirstNumber, To: v.LastNumber, Total: v.Total}
	}
	return out, nil
}
