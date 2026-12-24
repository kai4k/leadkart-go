// invoice_list_reader_pg.go — the read side of the invoices list: each row an invoice with what its
// receivable says it still owes.

package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// InvoiceListReader is the pgx/sqlc-backed [query.InvoiceReader]. Tenant-scoped twice: every statement
// filters tenant_id and the transaction binds the tenant GUC so RLS holds.
type InvoiceListReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewInvoiceListReader wires the reader.
func NewInvoiceListReader(pool *pgxpool.Pool, tx *pg.Transactor) *InvoiceListReader {
	return &InvoiceListReader{tx: tx, q: db.New(pool)}
}

var _ query.InvoiceReader = (*InvoiceListReader)(nil)

// ListInvoices satisfies [query.InvoiceReader]. The statements carry their filters as catch-all arms, so
// they plan custom ([pg.Transactor.JoinTxPgxTenantCustomPlans]).
func (s *InvoiceListReader) ListInvoices(ctx context.Context, tenantID tenancy.ID, q query.InvoiceReadQuery, cursor pagination.Cursor, limit int) ([]query.InvoiceRowView, error) {
	params, err := invoicePageParams(tenantID, q, cursor, limit)
	if err != nil {
		return nil, err
	}
	out := []query.InvoiceRowView{}
	err = s.tx.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := listInvoices(ctx, s.q.WithTx(tx), params)
		if qerr != nil {
			return fmt.Errorf("orders invoices: list: %w", qerr)
		}
		for _, r := range rows {
			out = append(out, query.InvoiceRowView{
				ID: optionalID(r.ID), Number: r.NumberDisplay, IssuedAt: pgconv.TimeFromPg(r.IssuedAt), OrderID: optionalID(r.OrderID),
				CustomerLeadID: optionalID(r.CustomerLeadID), CustomerName: r.BuyerName, BuyerGSTIN: r.BuyerGstin, PlaceOfSupply: r.PlaceOfSupply,
				TaxablePaise: r.SubtotalPaise, CGSTPaise: r.CgstPaise, SGSTPaise: r.SgstPaise, IGSTPaise: r.IgstPaise,
				RoundOffPaise: r.RoundOffPaise, GrandTotalPaise: r.GrandTotalPaise, OutstandingPaise: r.OutstandingPaise,
				DueOn: pgconv.TimeFromPgDate(r.DueOn), Cancelled: r.Cancelled,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CountInvoices counts the rows ListInvoices would page through, at most limit.
func (s *InvoiceListReader) CountInvoices(ctx context.Context, tenantID tenancy.ID, q query.InvoiceReadQuery, limit int) (int, error) {
	params, err := invoiceCountParams(tenantID, q, limit)
	if err != nil {
		return 0, err
	}
	var n int64
	err = s.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		switch p := params.(type) {
		case db.CountInvoicesCappedParams:
			n, qerr = s.q.WithTx(tx).CountInvoicesCapped(ctx, p)
		case db.CountOpenInvoicesCappedParams:
			n, qerr = s.q.WithTx(tx).CountOpenInvoicesCapped(ctx, p)
		case db.CountCancelledInvoicesCappedParams:
			n, qerr = s.q.WithTx(tx).CountCancelledInvoicesCapped(ctx, p)
		}
		if qerr != nil {
			return fmt.Errorf("orders invoices: count: %w", qerr)
		}
		return nil
	})
	return int(n), err
}

// invoiceCountParams binds the count of the statement the list would run for q.
func invoiceCountParams(tenantID tenancy.ID, q query.InvoiceReadQuery, limit int) (any, error) {
	q.Sort.Dir = listquery.Desc
	params, err := invoicePageParams(tenantID, q, pagination.Cursor{}, limit)
	if err != nil {
		return nil, err
	}
	rowCap := int32(limit) //nolint:gosec // the export cap + 1
	switch p := params.(type) {
	case db.ListOpenInvoicesDescParams:
		return db.CountOpenInvoicesCappedParams{
			TenantID: p.TenantID, RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, CustomerLeadID: p.CustomerLeadID,
			IssuedFrom: p.IssuedFrom, IssuedTo: p.IssuedTo, DueFrom: p.DueFrom, DueTo: p.DueTo, RowCap: rowCap,
		}, nil
	case db.ListCancelledInvoicesDescParams:
		return db.CountCancelledInvoicesCappedParams{
			TenantID: p.TenantID, RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, CustomerLeadID: p.CustomerLeadID,
			IssuedFrom: p.IssuedFrom, IssuedTo: p.IssuedTo, RowCap: rowCap,
		}, nil
	case db.ListInvoicesDescParams:
		return db.CountInvoicesCappedParams{
			TenantID: p.TenantID, RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, CustomerLeadID: p.CustomerLeadID,
			IssuedFrom: p.IssuedFrom, IssuedTo: p.IssuedTo, NumberSeq: p.NumberSeq, Number: p.Number,
			DueFrom: p.DueFrom, DueTo: p.DueTo, Paid: p.Paid, Cancelled: p.Cancelled, RowCap: rowCap,
		}, nil
	}
	return nil, fmt.Errorf("orders invoices: no count statement for %T", params)
}

// invoicePageParams picks the statement for q and binds it. An empty cursor binds the sentinel every row
// follows in the sort's direction, so the keyset is a plain row comparison the walk starts from.
//
// An open or overdue list holds only invoices whose receivable is open: one issued a moment ago is on every other
// list but not on those until its receivable opens. With no number, open and overdue read the open statements,
// which start from the open receivables, and cancelled reads the statements that start from the cancellation notes.
func invoicePageParams(tenantID tenancy.ID, q query.InvoiceReadQuery, cursor pagination.Cursor, limit int) (any, error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	lead := pgtype.UUID{}
	if q.CustomerLeadID != "" {
		if lead, err = parseUUID("customer lead id", q.CustomerLeadID); err != nil {
			return nil, err
		}
	}
	leadIDs, err := pgconv.ParseUUIDs("orders invoices: scoped lead id", q.LeadIDs)
	if err != nil {
		return nil, err
	}
	asc := q.Sort.Dir == listquery.Asc
	at, id := pgconv.PgTimestampAfterAll(), pgconv.PgUUID(uuid.Max)
	if asc {
		at, id = pgconv.PgTimestampBeforeAll(), pgconv.PgUUID(uuid.Nil)
	}
	if cursor.ID != "" {
		at = pgconv.PgRequiredTimestamp(cursor.SortValue)
		if id, err = parseUUID("cursor id", cursor.ID); err != nil {
			return nil, err
		}
	}
	p := db.ListInvoicesDescParams{
		TenantID: tid, RestrictLeads: q.RestrictToLeads, LeadIds: leadIDs, CustomerLeadID: lead, Number: q.Number,
		IssuedFrom: pgconv.PgTimestampPtr(q.IssuedFrom), IssuedTo: pgconv.PgTimestampPtr(q.IssuedTo),
		CursorIssuedAt: at, CursorID: id,
		//nolint:gosec // limit is a clamped page size + 1 (at most 201)
		RowLimit: int32(limit),
	}
	if q.NumberSeq != 0 {
		p.NumberSeq = &q.NumberSeq
	}
	owed := false
	switch q.Status {
	case query.InvoiceCancelled:
		p.Cancelled = new(true)
	case query.InvoicePaid:
		p.Cancelled, p.Paid = new(false), new(true)
	case query.InvoiceOpen:
		owed, p.DueFrom = true, pgconv.PgDate(q.Today)
	case query.InvoiceOverdue:
		owed, p.DueTo = true, pgconv.PgDate(q.Today.AddDate(0, 0, -1))
	}
	if owed {
		p.Cancelled, p.Paid = new(false), new(false)
	}
	if owed && q.NumberSeq == 0 {
		return openParams(p, asc), nil
	}
	if q.Status == query.InvoiceCancelled && q.NumberSeq == 0 {
		return cancelledParams(p, asc), nil
	}
	if asc {
		return db.ListInvoicesAscParams(p), nil
	}
	return p, nil
}

// openParams binds the statements that start from the open receivables.
func openParams(p db.ListInvoicesDescParams, asc bool) any {
	o := db.ListOpenInvoicesDescParams{
		TenantID: p.TenantID, RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, CustomerLeadID: p.CustomerLeadID,
		IssuedFrom: p.IssuedFrom, IssuedTo: p.IssuedTo, DueFrom: p.DueFrom, DueTo: p.DueTo,
		CursorIssuedAt: p.CursorIssuedAt, CursorID: p.CursorID, RowLimit: p.RowLimit,
	}
	if asc {
		return db.ListOpenInvoicesAscParams(o)
	}
	return o
}

// cancelledParams binds the statements that start from the cancellation notes.
func cancelledParams(p db.ListInvoicesDescParams, asc bool) any {
	c := db.ListCancelledInvoicesDescParams{
		TenantID: p.TenantID, RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, CustomerLeadID: p.CustomerLeadID,
		IssuedFrom: p.IssuedFrom, IssuedTo: p.IssuedTo, CursorIssuedAt: p.CursorIssuedAt, CursorID: p.CursorID, RowLimit: p.RowLimit,
	}
	if asc {
		return db.ListCancelledInvoicesAscParams(c)
	}
	return c
}

// listInvoices runs the statement params were built for.
func listInvoices(ctx context.Context, q *db.Queries, params any) ([]db.ListInvoicesDescRow, error) {
	switch p := params.(type) {
	case db.ListInvoicesDescParams:
		return q.ListInvoicesDesc(ctx, p)
	case db.ListInvoicesAscParams:
		rows, err := q.ListInvoicesAsc(ctx, p)
		return invoiceRows(rows, func(r db.ListInvoicesAscRow) db.ListInvoicesDescRow { return db.ListInvoicesDescRow(r) }), err
	case db.ListOpenInvoicesDescParams:
		rows, err := q.ListOpenInvoicesDesc(ctx, p)
		return invoiceRows(rows, func(r db.ListOpenInvoicesDescRow) db.ListInvoicesDescRow { return db.ListInvoicesDescRow(r) }), err
	case db.ListOpenInvoicesAscParams:
		rows, err := q.ListOpenInvoicesAsc(ctx, p)
		return invoiceRows(rows, func(r db.ListOpenInvoicesAscRow) db.ListInvoicesDescRow { return db.ListInvoicesDescRow(r) }), err
	case db.ListCancelledInvoicesDescParams:
		rows, err := q.ListCancelledInvoicesDesc(ctx, p)
		return invoiceRows(rows, func(r db.ListCancelledInvoicesDescRow) db.ListInvoicesDescRow { return db.ListInvoicesDescRow(r) }), err
	case db.ListCancelledInvoicesAscParams:
		rows, err := q.ListCancelledInvoicesAsc(ctx, p)
		return invoiceRows(rows, func(r db.ListCancelledInvoicesAscRow) db.ListInvoicesDescRow { return db.ListInvoicesDescRow(r) }), err
	}
	return nil, fmt.Errorf("orders invoices: no list statement for %T", params)
}

func invoiceRows[T any](rows []T, to func(T) db.ListInvoicesDescRow) []db.ListInvoicesDescRow {
	out := make([]db.ListInvoicesDescRow, len(rows))
	for i, r := range rows {
		out[i] = to(r)
	}
	return out
}
