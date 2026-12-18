// receipt_reads_pg.go — the receipts list (GET /orders/receipts): a budgeted walk of the sort's index answers keys, and the rows of the page
// (with the two facts a stall needs) are read by id.

//go:generate go run ./receiptsqlgen/gen

package adapters

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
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
	searching                     bool // a text was typed: the walk keeps the receipts it matches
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
		a.searching, a.numberPrefix, a.referencePrefix = true, s.NumberPrefix, s.ReferencePrefix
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

// receiptWalk is the index a receipts read walks (the statements' `walk` selector): the company's list, one customer's, one order's or the rare
// statuses' partial index. Every other filter, a rep's or a team's scope included, is a residual of the walk.
type receiptWalk string

const (
	walkCompany  receiptWalk = "all"
	walkCustomer receiptWalk = "customer"
	walkOrder    receiptWalk = "order"
	walkRare     receiptWalk = "rare"
)

// rareStatuses are the statuses idx_orders_receipts_rare_* hold.
var rareStatuses = []string{"cancelled", "pending", "held"}

// walkOf is the walk a filter needs: an order's, a customer's (a customer outside the caller's scope reads nothing: ok false), the rare
// statuses' index when every status asked is one of them, else the company's. A customer's walk keeps no scope residual, the customer being
// in it (or the read not scoped).
func walkOf(f query.ReceiptFilter, a *receiptsListArgs) (w receiptWalk, ok bool) {
	if f.CustomerLeadID != "" {
		if a.restrict && !slices.Contains(a.leads, a.customer) {
			return walkCustomer, false
		}
		a.restrict = false
	}
	switch {
	case f.OrderID != "":
		return walkOrder, true
	case f.CustomerLeadID != "":
		return walkCustomer, true
	case len(a.statuses) > 0 && !slices.ContainsFunc(a.statuses, func(s string) bool { return !slices.Contains(rareStatuses, s) }):
		return walkRare, true
	}
	return walkCompany, true
}

// hasResidual says whether any filter is left over the walk's index as a residual: a walk with none keeps every entry it reads, so it stops
// at the page; one with some reads up to the scan budget to find it.
func hasResidual(a receiptsListArgs, w receiptWalk, sort listquery.Sort) bool {
	datesResidual := sort.Key == "amount" && (a.from.Valid || a.to.Valid)
	customerResidual := w == walkOrder && a.customer.Valid
	return len(a.statuses) > 0 || len(a.methods) > 0 || a.restrict || a.searching || datesResidual || customerResidual
}

// ScopeWalkMaxCustomers is the most paying customers a rep's scope may have to be read customer by customer: past it the scope is a residual of
// the company's walk. A customer walk is a seek on the customer's own index: one page of the scope reads a page's keys of each customer, so the
// merge reads at most this many × (page + 1) entries when no residual drops rows, and the budget split across them when one does. (Main read
// the same bound in one statement: measured on 80,000 receipts of 8,000 customers, the first page cost 2.6 ms at 100 customers, 4.8 ms at 200 and
// 46 to 69 ms at 800 to 2,000.)
const ScopeWalkMaxCustomers = query.MaxReceiptSearchCustomers

// ListReceiptsPage satisfies [query.ReceiptListReader]: a walk of the sort's index under the list scan budget ([pagination.ScanBudget]), the
// filters the index does not serve and a typed text residual (ADR 0089; PROGRAM.md, LIST SCAN BUDGET). The walk answers keys; the rows of the
// page are read by id in the same REPEATABLE READ snapshot ([pg.Transactor.JoinTxPgxTenantSnapshot]), so a receipt changed between the two
// statements is shown as the walk saw it. A walk that spent its budget before the page filled answers the short page it has and the key to
// resume after.
//
// A rep's scope (a team's) is the one read that picks its walk by who asks: its leads are reduced to the customers that have paid (one probe a lead
// of the scope), and a scope of at most [ScopeWalkMaxCustomers] of them is read customer by customer on each customer's own index and merged
// ([readScope]); a wider one, whose share of the company is high, is the company's walk with the scope as a residual.
func (r *ReceiptReader) ListReceiptsPage(ctx context.Context, tenantID tenant.ID, f query.ReceiptFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (query.ReceiptScan, error) {
	a, err := receiptsListArgsOf(tenantID, f, sort, cursor, limit)
	if err != nil {
		return query.ReceiptScan{}, err
	}
	walk, ok := walkOf(f, &a)
	if !ok {
		return query.ReceiptScan{Rows: []query.ReceiptRow{}}, nil
	}
	var scan query.ReceiptScan
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		var keys []query.ReceiptRow
		var stop *query.ReceiptRow
		var qerr error
		switch customers, scoped, serr := scopeCustomers(ctx, q, walk, a); {
		case serr != nil:
			return fmt.Errorf("orders receipts: list: %w", serr)
		case scoped && len(customers) == 0:
			scan.Rows = []query.ReceiptRow{}
			return nil
		case scoped && len(customers) <= ScopeWalkMaxCustomers:
			keys, stop, qerr = readScope(ctx, q, sort, a, customers, limit)
		default:
			var rows []pagination.WalkRow[query.ReceiptRow]
			if rows, qerr = walkReceipts(ctx, q, sort, walk, a, pagination.ScanBudget); qerr == nil {
				keys, stop = pagination.ResolveWalk(rows, limit, pagination.ScanBudget)
			}
		}
		if qerr != nil {
			return fmt.Errorf("orders receipts: list: %w", qerr)
		}
		page, qerr := receiptsByKeys(ctx, q, a.tenant, keys)
		if qerr != nil {
			return fmt.Errorf("orders receipts: list: %w", qerr)
		}
		scan.Rows = page
		if stop != nil && len(keys) < limit {
			scan.Resume = stop
		}
		return nil
	})
	if err != nil {
		return query.ReceiptScan{}, err
	}
	return scan, nil
}

// scopeCustomers reduces a rep's scope to the customers that have receipts, when the read is one the scope can be walked for: the company's list of a
// scoped caller. scoped is false for every other read (a customer's, an order's, the rare statuses', the company's of someone who sees all).
func scopeCustomers(ctx context.Context, q *db.Queries, walk receiptWalk, a receiptsListArgs) (customers []pgtype.UUID, scoped bool, err error) {
	if walk != walkCompany || !a.restrict {
		return nil, false, nil
	}
	customers, err = q.ListReceiptCustomersOfScope(ctx, db.ListReceiptCustomersOfScopeParams{TenantID: a.tenant, LeadIds: a.leads})
	if err != nil {
		return nil, true, fmt.Errorf("the scope's customers: %w", err)
	}
	return customers, true, nil
}

// readScope walks each customer of the scope on the customer's own index and merges the walks ([pagination.MergeWalks]). A walk with no residual to
// drop its rows ends at the page (a page plus its look-ahead row of entries, so the merge reads customers × that at most); a walk with one gets
// its share of the scan budget, the way the contact list's walks per state do, and the page is complete up to the earliest key a walk stopped at.
// The customers are in the scope by construction, so no walk carries the scope as a residual.
func readScope(ctx context.Context, q *db.Queries, sort listquery.Sort, a receiptsListArgs, customers []pgtype.UUID, limit int) (keys []query.ReceiptRow, stop *query.ReceiptRow, err error) {
	one := a
	one.restrict = false
	budget := pagination.ScanBudget
	if hasResidual(one, walkCustomer, sort) {
		budget = max(1, pagination.ScanBudget/len(customers))
	}
	outcomes := make([]pagination.WalkOutcome[query.ReceiptRow], 0, len(customers))
	for _, c := range customers {
		one.customer = c
		rows, werr := walkReceipts(ctx, q, sort, walkCustomer, one, budget)
		if werr != nil {
			return nil, nil, werr
		}
		found, end := pagination.ResolveWalk(rows, limit, budget)
		outcomes = append(outcomes, pagination.WalkOutcome[query.ReceiptRow]{Keys: found, Stop: end})
	}
	keys, stop = pagination.MergeWalks(outcomes, receiptKeyOrder(sort), limit)
	return keys, stop, nil
}

// receiptKeyOrder orders two walk keys as the sort does: its value, then the id the same way (descending reverses both).
func receiptKeyOrder(sort listquery.Sort) func(a, b query.ReceiptRow) int {
	return func(a, b query.ReceiptRow) int {
		c := a.ReceivedOn.Compare(b.ReceivedOn)
		if sort.Key == "amount" {
			c = cmp.Compare(a.AmountPaise, b.AmountPaise)
		}
		if c == 0 {
			c = strings.Compare(a.ID, b.ID)
		}
		if sort.Desc() {
			return -c
		}
		return c
	}
}

// receiptsByKeys reads the rows of the keys a walk answered, in the keys' order.
func receiptsByKeys(ctx context.Context, q *db.Queries, tenantID pgtype.UUID, keys []query.ReceiptRow) ([]query.ReceiptRow, error) {
	if len(keys) == 0 {
		return []query.ReceiptRow{}, nil
	}
	ids := make([]pgtype.UUID, 0, len(keys))
	for _, k := range keys {
		id, err := pgconv.ParseUUID("orders receipts: a walk's id", k.ID)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	rows, err := q.ListReceiptsByIDs(ctx, db.ListReceiptsByIDsParams{TenantID: tenantID, Ids: ids})
	if err != nil {
		return nil, err
	}
	byID := make(map[string]query.ReceiptRow, len(rows))
	for _, x := range rows {
		id := pgconv.UUIDFromPg(x.ID).String()
		byID[id] = query.ReceiptRow{
			ReceiptRowView: query.ReceiptRowView{
				ID: id, Number: documentnumber.Format(documentnumber.KindReceipt, x.NumberSeq),
				CustomerLeadID: pgconv.UUIDFromPg(x.CustomerLeadID).String(), AmountPaise: x.AmountPaise, OnAccountPaise: x.OnAccountPaise,
				RefundedPaise: x.RefundedPaise, Method: x.Method, Reference: x.Reference, ReceivedOn: pgconv.TimeFromPgDate(x.ReceivedOn),
				OrderID: optionalID(x.OrderID), OrderNumber: orderNumber(x.OrderNumberSeq), Earmark: x.Earmark, EarmarkReason: x.EarmarkReason, CancelledAt: pgconv.TimePtrFromPg(x.CancelledAt),
			},
			CreatedAt: pgconv.TimeFromPg(x.CreatedAt), PendingSince: pgconv.TimeFromPg(x.PendingSince), OrderInvoicedAt: pgconv.TimePtrFromPg(x.OrderInvoicedAt), OrderEffectPending: x.OrderEffectPending,
		}
	}
	out := make([]query.ReceiptRow, 0, len(keys))
	for _, k := range keys {
		// one REPEATABLE READ snapshot reads the walk and the page, and a receipt is never deleted: every key has its row
		if row, ok := byID[k.ID]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

// walkReceipts runs the sort's walk and answers its rows as keys in the sort.
func walkReceipts(ctx context.Context, q *db.Queries, sort listquery.Sort, walk receiptWalk, a receiptsListArgs, scanBudget int) ([]pagination.WalkRow[query.ReceiptRow], error) {
	budget, page := int32(scanBudget), a.limit //nolint:gosec // G115: the budget is at most 1,000
	res := hasResidual(a, walk, sort)
	var rows []db.WalkReceiptsByDateDescRow
	var err error
	switch sort.String() {
	case "date:desc":
		rows, err = q.WalkReceiptsByDateDesc(ctx, db.WalkReceiptsByDateDescParams{ScanBudget: budget, CursorDate: a.cursorDate, CursorID: a.cursorID, Statuses: a.statuses, Methods: a.methods,
			RestrictLeads: a.restrict, LeadIds: a.leads, Customer: a.customer, Searching: a.searching, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix,
			SearchLeadIds: a.searchLeads, WalkTenant: a.tenant, Walk: string(walk), ForOrder: a.order, ReceivedFrom: a.from, ReceivedTo: a.to, HasResidual: res, PageSize: page})
	case "date:asc":
		var got []db.WalkReceiptsByDateAscRow
		got, err = q.WalkReceiptsByDateAsc(ctx, db.WalkReceiptsByDateAscParams{ScanBudget: budget, CursorDate: a.cursorDate, CursorID: a.cursorID, Statuses: a.statuses, Methods: a.methods,
			RestrictLeads: a.restrict, LeadIds: a.leads, Customer: a.customer, Searching: a.searching, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix,
			SearchLeadIds: a.searchLeads, WalkTenant: a.tenant, Walk: string(walk), ForOrder: a.order, ReceivedFrom: a.from, ReceivedTo: a.to, HasResidual: res, PageSize: page})
		rows = convertWalkRows(got, func(x db.WalkReceiptsByDateAscRow) db.WalkReceiptsByDateDescRow {
			return db.WalkReceiptsByDateDescRow(x)
		})
	case "amount:desc":
		var got []db.WalkReceiptsByAmountDescRow
		got, err = q.WalkReceiptsByAmountDesc(ctx, db.WalkReceiptsByAmountDescParams{ScanBudget: budget, CursorNum: a.cursorNum, CursorID: a.cursorID, Statuses: a.statuses, Methods: a.methods,
			ReceivedFrom: a.from, ReceivedTo: a.to, RestrictLeads: a.restrict, LeadIds: a.leads, Customer: a.customer, Searching: a.searching, NumberPrefix: a.numberPrefix,
			ReferencePrefix: a.referencePrefix, SearchLeadIds: a.searchLeads, WalkTenant: a.tenant, Walk: string(walk), ForOrder: a.order, HasResidual: res, PageSize: page})
		rows = convertWalkRows(got, func(x db.WalkReceiptsByAmountDescRow) db.WalkReceiptsByDateDescRow {
			return db.WalkReceiptsByDateDescRow(x)
		})
	case "amount:asc":
		var got []db.WalkReceiptsByAmountAscRow
		got, err = q.WalkReceiptsByAmountAsc(ctx, db.WalkReceiptsByAmountAscParams{ScanBudget: budget, CursorNum: a.cursorNum, CursorID: a.cursorID, Statuses: a.statuses, Methods: a.methods,
			ReceivedFrom: a.from, ReceivedTo: a.to, RestrictLeads: a.restrict, LeadIds: a.leads, Customer: a.customer, Searching: a.searching, NumberPrefix: a.numberPrefix,
			ReferencePrefix: a.referencePrefix, SearchLeadIds: a.searchLeads, WalkTenant: a.tenant, Walk: string(walk), ForOrder: a.order, HasResidual: res, PageSize: page})
		rows = convertWalkRows(got, func(x db.WalkReceiptsByAmountAscRow) db.WalkReceiptsByDateDescRow {
			return db.WalkReceiptsByDateDescRow(x)
		})
	default:
		return nil, fmt.Errorf("orders receipts: no statement for the sort %q", sort)
	}
	if err != nil {
		return nil, err
	}
	out := make([]pagination.WalkRow[query.ReceiptRow], len(rows))
	for i, x := range rows {
		out[i] = pagination.WalkRow[query.ReceiptRow]{
			Key:     query.ReceiptRow{ReceiptRowView: query.ReceiptRowView{ID: pgconv.UUIDFromPg(x.ID).String(), ReceivedOn: pgconv.TimeFromPgDate(x.ReceivedOn), AmountPaise: x.AmountPaise}},
			Matched: x.Matched, IsLast: x.IsLast, Scanned: x.Scanned, N: x.N}
	}
	return out, nil
}

func convertWalkRows[S any](rows []S, to func(S) db.WalkReceiptsByDateDescRow) []db.WalkReceiptsByDateDescRow {
	out := make([]db.WalkReceiptsByDateDescRow, len(rows))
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
