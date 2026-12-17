// receipt_reads_pg.go — the receipts list (GET /orders/receipts), read as the list shows it: a receipt's row and the two
// facts its stall needs, in one statement.

package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// ReceiptReader is the pgx/sqlc-backed [query.ReceiptListReader]. Tenant-scoped twice: the statement filters tenant_id
// and the transaction binds the tenant GUC so RLS holds.
type ReceiptReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReceiptReader wires the reader.
func NewReceiptReader(pool *pgxpool.Pool, tx *pg.Transactor) *ReceiptReader {
	return &ReceiptReader{tx: tx, q: db.New(pool)}
}

var _ query.ReceiptListReader = (*ReceiptReader)(nil)

// receiptsListArgs are the values every receipts statement binds: the filters, the page size and the keyset bound. The sort's
// statement takes the bound as its date or its number ([receiptsPage]).
type receiptsListArgs struct {
	tenant                        pgtype.UUID
	customer, order               pgtype.UUID
	restrict                      bool
	leads, searchLeads            []pgtype.UUID
	methods, statuses             []string
	from, to                      pgtype.Date
	searching                     bool
	numberPrefix, referencePrefix string
	cursorDate                    pgtype.Date
	cursorNum                     int64
	cursorID                      pgtype.UUID
	limit                         int32
}

// receiptsListArgsOf binds a receipts list read. The first page starts at the sort's bound: above every row for a descending
// walk, below every row for an ascending one (never a NULL arm, ADR 0089 §2); a later page, after the cursor's row.
func receiptsListArgsOf(tenantID tenant.ID, f query.ReceiptFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (receiptsListArgs, error) {
	var a receiptsListArgs
	var err error
	if a.tenant, err = pgconv.ParseUUID("orders receipts: tenant id", tenantID.String()); err != nil {
		return a, err
	}
	optional := func(what, id string) (pgtype.UUID, error) {
		if id == "" {
			return pgtype.UUID{}, nil
		}
		return pgconv.ParseUUID(what, id)
	}
	if a.customer, err = optional("orders receipts: customer lead id", f.CustomerLeadID); err != nil {
		return a, err
	}
	if a.order, err = optional("orders receipts: order id", f.OrderID); err != nil {
		return a, err
	}
	// never nil: a nil array binds as NULL and `= ANY(NULL)` would match nothing by accident
	if a.leads, err = pgconv.ParseUUIDs("orders receipts: scoped lead id", f.LeadIDs); err != nil {
		return a, err
	}
	a.restrict = f.RestrictToLeads
	a.methods, a.statuses = append([]string{}, f.Methods...), append([]string{}, f.Statuses...)
	a.from, a.to = civilDate(f.ReceivedFrom), civilDate(f.ReceivedTo)
	// no matched customer binds NULL (never an empty array): the customer arm of the search then folds away under a custom plan
	if s := f.Search; s != nil {
		a.searching, a.numberPrefix, a.referencePrefix = true, s.NumberPrefix, s.ReferencePrefix
		if len(s.LeadIDs) > 0 {
			if a.searchLeads, err = pgconv.ParseUUIDs("orders receipts: matched customer id", s.LeadIDs); err != nil {
				return a, err
			}
		}
	}
	desc := sort.Desc()
	a.cursorDate = pgconv.PgDateBeforeAll() // an ascending walk starts before every date
	if desc {
		a.cursorDate = pgconv.PgDate(pagination.FirstPageTime(true))
	}
	a.cursorNum, a.cursorID = pagination.FirstPageNum(desc), pgconv.PgUUID(uuid.Max)
	if !desc {
		a.cursorID = pgconv.PgUUID(uuid.Nil)
	}
	if cursor.ID != "" {
		id, perr := uuid.Parse(cursor.ID)
		if perr != nil {
			return a, fmt.Errorf("orders receipts: parse cursor id: %w", perr)
		}
		a.cursorID = pgconv.PgUUID(id)
		if !cursor.SortValue.IsZero() {
			a.cursorDate = pgconv.PgDate(cursor.SortValue)
		}
		if cursor.Num != nil {
			a.cursorNum = *cursor.Num
		}
	}
	//nolint:gosec // limit is a clamped page size + 1 (at most 201)
	a.limit = int32(limit)
	return a, nil
}

// civilDate is a nullable date of a nil or set civil day.
func civilDate(t *time.Time) pgtype.Date {
	if t == nil {
		return pgconv.PgDate(time.Time{}) // NULL: an open end
	}
	return pgconv.PgDate(*t)
}

// ListReceiptsPage satisfies [query.ReceiptListReader]: the sort's own statement, one per sort and direction, each served by
// its own index. The statements carry their filters as arms that fold under a custom plan
// ([pg.Transactor.JoinTxPgxTenantCustomPlans]).
func (r *ReceiptReader) ListReceiptsPage(ctx context.Context, tenantID tenant.ID, f query.ReceiptFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) ([]query.ReceiptRow, error) {
	a, err := receiptsListArgsOf(tenantID, f, sort, cursor, limit)
	if err != nil {
		return nil, err
	}
	out := []query.ReceiptRow{}
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.listBySort(ctx, r.q.WithTx(tx), sort, a)
		if qerr != nil {
			return fmt.Errorf("orders receipts: list: %w", qerr)
		}
		for _, x := range rows {
			out = append(out, query.ReceiptRow{
				ReceiptRowView: query.ReceiptRowView{
					ID: pgconv.UUIDFromPg(x.ID).String(), Number: documentnumber.Format(documentnumber.KindReceipt, x.NumberSeq),
					CustomerLeadID: pgconv.UUIDFromPg(x.CustomerLeadID).String(), AmountPaise: x.AmountPaise, OnAccountPaise: x.OnAccountPaise,
					RefundedPaise: x.RefundedPaise, Method: x.Method, Reference: x.Reference, ReceivedOn: pgconv.TimeFromPgDate(x.ReceivedOn),
					OrderID: optionalID(x.OrderID), OrderNumber: orderNumber(x.OrderNumberSeq), Earmark: x.Earmark, EarmarkReason: x.EarmarkReason, CancelledAt: pgconv.TimePtrFromPg(x.CancelledAt),
				},
				CreatedAt: pgconv.TimeFromPg(x.CreatedAt), PendingSince: pgconv.TimeFromPg(x.PendingSince), OrderInvoicedAt: pgconv.TimePtrFromPg(x.OrderInvoicedAt), OrderEffectPending: x.OrderEffectPending,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// listBySort runs the statement of the sort; its rows are converted to the date-descending row type (the four row types
// carry the same columns).
func (r *ReceiptReader) listBySort(ctx context.Context, q *db.Queries, sort listquery.Sort, a receiptsListArgs) ([]db.ListReceiptsByDateDescRow, error) {
	switch sort.String() {
	case "date:desc":
		return q.ListReceiptsByDateDesc(ctx, db.ListReceiptsByDateDescParams{TenantID: a.tenant, CustomerLeadID: a.customer, OrderID: a.order,
			RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to,
			Searching: a.searching, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, SearchLeadIds: a.searchLeads,
			CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
	case "date:asc":
		rows, err := q.ListReceiptsByDateAsc(ctx, db.ListReceiptsByDateAscParams{TenantID: a.tenant, CustomerLeadID: a.customer, OrderID: a.order,
			RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to,
			Searching: a.searching, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, SearchLeadIds: a.searchLeads,
			CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsByDateAscRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "amount:desc":
		rows, err := q.ListReceiptsByAmountDesc(ctx, db.ListReceiptsByAmountDescParams{TenantID: a.tenant, CustomerLeadID: a.customer, OrderID: a.order,
			RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to,
			Searching: a.searching, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, SearchLeadIds: a.searchLeads,
			CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsByAmountDescRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "amount:asc":
		rows, err := q.ListReceiptsByAmountAsc(ctx, db.ListReceiptsByAmountAscParams{TenantID: a.tenant, CustomerLeadID: a.customer, OrderID: a.order,
			RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to,
			Searching: a.searching, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, SearchLeadIds: a.searchLeads,
			CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsByAmountAscRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	}
	return nil, fmt.Errorf("orders receipts: no statement for the sort %q", sort)
}

func convertReceiptRows[S any](rows []S, to func(S) db.ListReceiptsByDateDescRow) []db.ListReceiptsByDateDescRow {
	out := make([]db.ListReceiptsByDateDescRow, len(rows))
	for i, x := range rows {
		out[i] = to(x)
	}
	return out
}

// orderNumber is an order's number as people know it (SO-0042), "" when the receipt has no order (0: none).
func orderNumber(seq int64) string {
	if seq == 0 {
		return ""
	}
	return documentnumber.Format(documentnumber.KindSalesOrder, seq)
}
