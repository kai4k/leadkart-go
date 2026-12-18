// receipt_reads_pg.go — the receipts list (GET /orders/receipts), read as the list shows it: a receipt's row and the two
// facts its stall needs, in one statement.

package adapters

import (
	"context"
	"fmt"
	"slices"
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
// statement takes the bound as its date or its amount ([receiptsPage]).
type receiptsListArgs struct {
	tenant                        pgtype.UUID
	customer, order               pgtype.UUID
	restrict                      bool
	leads, searchLeads            []pgtype.UUID
	methods, statuses             []string
	from, to                      pgtype.Date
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
	if s := f.Search; s != nil {
		a.numberPrefix, a.referencePrefix = s.NumberPrefix, s.ReferencePrefix
		if a.searchLeads, err = pgconv.ParseUUIDs("orders receipts: matched customer id", s.LeadIDs); err != nil {
			return a, err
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

// receiptsRead is which of the four statements of a sort answers a list read (ADR 0089 sections 6 and 7): a typed text reads the
// matching statement; an order's receipts its own walk; a customer's, and a rep's scope's up to [ScopeWalkMaxCustomers] customers', the customers' walk (one per customer); the rest, a larger scope too, the company's statement.
type receiptsRead int

const (
	readCompany receiptsRead = iota
	readCustomers
	readOrder
	readMatching
)

// ScopeWalkMaxCustomers is the most customers of a rep's scope a list walks one by one: the walk is a seek per customer and
// step, so its cost grows with the scope (measured on 80,000 receipts of 8,000 customers, the first page: 2.6 ms at 100
// customers, 4.8 ms at 200, 9.3 ms at 400, 46 to 69 ms at 800 to 2,000). A larger scope reads the company's walk of the sort's index with the
// scope as a residual: 0.1 to 0.3 ms when the scope's receipts are spread over the dates, and about 9 ms (the index read to its
// oldest end, whatever the scope's size) when they are the company's oldest. Both are EXPLAIN-gated
// (receipt_reads_explain_integration_test.go); TestWalksPerCustomer_SwitchesAtTheScopeThreshold holds the switch.
const ScopeWalkMaxCustomers = 200

// walksPerCustomer is whether a rep's scope of n customers is read one customer at a time (else: the company's walk, the scope a residual).
func walksPerCustomer(n int) bool { return n <= ScopeWalkMaxCustomers }

// receiptsReadOf picks the statement of a list read and, for the customers' one, the customers it walks: the one named when it
// is in the caller's scope (none when it is not), else the scope's.
func receiptsReadOf(f query.ReceiptFilter, a *receiptsListArgs) receiptsRead {
	switch {
	case f.Search != nil:
		return readMatching
	case f.OrderID != "":
		return readOrder
	case f.CustomerLeadID != "":
		if a.restrict && !slices.ContainsFunc(a.leads, func(l pgtype.UUID) bool { return l == a.customer }) {
			a.leads = []pgtype.UUID{} // a customer outside the scope: nothing to read
		} else {
			a.leads = []pgtype.UUID{a.customer}
		}
		return readCustomers
	case f.RestrictToLeads:
		if !walksPerCustomer(len(a.leads)) {
			return readCompany // the scope is a residual of the company's walk (a.restrict, a.leads)
		}
		return readCustomers
	}
	return readCompany
}

// ListReceiptsPage satisfies [query.ReceiptListReader]: the statement the read needs ([receiptsReadOf]) of the sort, each served
// by its own index. The statements carry their filters as arms that fold under a custom plan
// ([pg.Transactor.JoinTxPgxTenantCustomPlans]). A typed text that matches more receipts by their number or reference than a read
// may hold is [query.ErrReceiptSearchTooBroad], counted before anything is read.
func (r *ReceiptReader) ListReceiptsPage(ctx context.Context, tenantID tenant.ID, f query.ReceiptFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) ([]query.ReceiptRow, error) {
	a, err := receiptsListArgsOf(tenantID, f, sort, cursor, limit)
	if err != nil {
		return nil, err
	}
	read := receiptsReadOf(f, &a)
	out := []query.ReceiptRow{}
	if read == readCustomers && len(a.leads) == 0 {
		return out, nil
	}
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if read == readMatching {
			//nolint:gosec // MaxReceiptSearchKeys is a small constant
			matches, cerr := q.CountReceiptSearchKeys(ctx, db.CountReceiptSearchKeysParams{TenantID: a.tenant, NumberPrefix: a.numberPrefix,
				ReferencePrefix: a.referencePrefix, CustomerLeadID: a.customer, OrderID: a.order, RestrictLeads: a.restrict, LeadIds: a.leads,
				Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, ProbeLimit: int32(query.MaxReceiptSearchKeys) + 1})
			if cerr != nil {
				return fmt.Errorf("orders receipts: count the text's matches: %w", cerr)
			}
			if int(matches) > query.MaxReceiptSearchKeys {
				return query.ErrReceiptSearchTooBroad
			}
		}
		rows, qerr := r.listBySort(ctx, q, read, sort, a)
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

// listBySort runs the statement of the read and the sort; its rows are converted to the date-descending row type (every
// statement carries the same columns).
func (r *ReceiptReader) listBySort(ctx context.Context, q *db.Queries, read receiptsRead, sort listquery.Sort, a receiptsListArgs) ([]db.ListReceiptsByDateDescRow, error) {
	switch read {
	case readCustomers:
		return listReceiptsOfCustomers(ctx, q, sort, a)
	case readOrder:
		return listReceiptsOfOrder(ctx, q, sort, a)
	case readMatching:
		return listReceiptsMatching(ctx, q, sort, a)
	}
	return listReceiptsOfCompany(ctx, q, sort, a)
}

func listReceiptsOfCompany(ctx context.Context, q *db.Queries, sort listquery.Sort, a receiptsListArgs) ([]db.ListReceiptsByDateDescRow, error) {
	switch sort.String() {
	case "date:desc":
		return q.ListReceiptsByDateDesc(ctx, db.ListReceiptsByDateDescParams{TenantID: a.tenant,
			RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
	case "date:asc":
		rows, err := q.ListReceiptsByDateAsc(ctx, db.ListReceiptsByDateAscParams{TenantID: a.tenant,
			RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsByDateAscRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "amount:desc":
		rows, err := q.ListReceiptsByAmountDesc(ctx, db.ListReceiptsByAmountDescParams{TenantID: a.tenant,
			RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsByAmountDescRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "amount:asc":
		rows, err := q.ListReceiptsByAmountAsc(ctx, db.ListReceiptsByAmountAscParams{TenantID: a.tenant,
			RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsByAmountAscRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	}
	return nil, fmt.Errorf("orders receipts: no statement for the sort %q", sort)
}

func listReceiptsOfCustomers(ctx context.Context, q *db.Queries, sort listquery.Sort, a receiptsListArgs) ([]db.ListReceiptsByDateDescRow, error) {
	switch sort.String() {
	case "date:desc":
		rows, err := q.ListReceiptsOfCustomersByDateDesc(ctx, db.ListReceiptsOfCustomersByDateDescParams{TenantID: a.tenant, LeadIds: a.leads, Methods: a.methods,
			Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsOfCustomersByDateDescRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "date:asc":
		rows, err := q.ListReceiptsOfCustomersByDateAsc(ctx, db.ListReceiptsOfCustomersByDateAscParams{TenantID: a.tenant, LeadIds: a.leads, Methods: a.methods,
			Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsOfCustomersByDateAscRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "amount:desc":
		rows, err := q.ListReceiptsOfCustomersByAmountDesc(ctx, db.ListReceiptsOfCustomersByAmountDescParams{TenantID: a.tenant, LeadIds: a.leads, Methods: a.methods,
			Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsOfCustomersByAmountDescRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "amount:asc":
		rows, err := q.ListReceiptsOfCustomersByAmountAsc(ctx, db.ListReceiptsOfCustomersByAmountAscParams{TenantID: a.tenant, LeadIds: a.leads, Methods: a.methods,
			Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsOfCustomersByAmountAscRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	}
	return nil, fmt.Errorf("orders receipts: no statement for the sort %q", sort)
}

func listReceiptsMatching(ctx context.Context, q *db.Queries, sort listquery.Sort, a receiptsListArgs) ([]db.ListReceiptsByDateDescRow, error) {
	key := int32(query.MaxReceiptSearchKeys) //nolint:gosec // a small constant
	switch sort.String() {
	case "date:desc":
		rows, err := q.ListReceiptsMatchingByDateDesc(ctx, db.ListReceiptsMatchingByDateDescParams{TenantID: a.tenant, NumberPrefix: a.numberPrefix, KeyLimit: key,
			ReferencePrefix: a.referencePrefix, CustomerLeadID: a.customer, OrderID: a.order, RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods,
			Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, SearchLeadIds: a.searchLeads, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsMatchingByDateDescRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "date:asc":
		rows, err := q.ListReceiptsMatchingByDateAsc(ctx, db.ListReceiptsMatchingByDateAscParams{TenantID: a.tenant, NumberPrefix: a.numberPrefix, KeyLimit: key,
			ReferencePrefix: a.referencePrefix, CustomerLeadID: a.customer, OrderID: a.order, RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods,
			Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, SearchLeadIds: a.searchLeads, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsMatchingByDateAscRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "amount:desc":
		rows, err := q.ListReceiptsMatchingByAmountDesc(ctx, db.ListReceiptsMatchingByAmountDescParams{TenantID: a.tenant, NumberPrefix: a.numberPrefix, KeyLimit: key,
			ReferencePrefix: a.referencePrefix, CustomerLeadID: a.customer, OrderID: a.order, RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods,
			Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, SearchLeadIds: a.searchLeads, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsMatchingByAmountDescRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "amount:asc":
		rows, err := q.ListReceiptsMatchingByAmountAsc(ctx, db.ListReceiptsMatchingByAmountAscParams{TenantID: a.tenant, NumberPrefix: a.numberPrefix, KeyLimit: key,
			ReferencePrefix: a.referencePrefix, CustomerLeadID: a.customer, OrderID: a.order, RestrictLeads: a.restrict, LeadIds: a.leads, Methods: a.methods,
			Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, SearchLeadIds: a.searchLeads, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsMatchingByAmountAscRow) db.ListReceiptsByDateDescRow {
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

func listReceiptsOfOrder(ctx context.Context, q *db.Queries, sort listquery.Sort, a receiptsListArgs) ([]db.ListReceiptsByDateDescRow, error) {
	switch sort.String() {
	case "date:desc":
		rows, err := q.ListReceiptsOfOrderByDateDesc(ctx, db.ListReceiptsOfOrderByDateDescParams{TenantID: a.tenant, OrderID: a.order, CustomerLeadID: a.customer, RestrictLeads: a.restrict,
			LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsOfOrderByDateDescRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "date:asc":
		rows, err := q.ListReceiptsOfOrderByDateAsc(ctx, db.ListReceiptsOfOrderByDateAscParams{TenantID: a.tenant, OrderID: a.order, CustomerLeadID: a.customer, RestrictLeads: a.restrict,
			LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsOfOrderByDateAscRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "amount:desc":
		rows, err := q.ListReceiptsOfOrderByAmountDesc(ctx, db.ListReceiptsOfOrderByAmountDescParams{TenantID: a.tenant, OrderID: a.order, CustomerLeadID: a.customer, RestrictLeads: a.restrict,
			LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsOfOrderByAmountDescRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	case "amount:asc":
		rows, err := q.ListReceiptsOfOrderByAmountAsc(ctx, db.ListReceiptsOfOrderByAmountAscParams{TenantID: a.tenant, OrderID: a.order, CustomerLeadID: a.customer, RestrictLeads: a.restrict,
			LeadIds: a.leads, Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertReceiptRows(rows, func(x db.ListReceiptsOfOrderByAmountAscRow) db.ListReceiptsByDateDescRow {
			return db.ListReceiptsByDateDescRow(x)
		}), err
	}
	return nil, fmt.Errorf("orders receipts: no statement for the sort %q", sort)
}
