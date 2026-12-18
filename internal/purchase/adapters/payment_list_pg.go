// payment_list_pg.go — the supplier payments list (GET /purchase/payments), one statement per sort (ADR 0089).

//go:generate go run ./paymentsqlgen/gen

package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// paymentsListArgs are the values every payments statement binds: the filters, the page size and the keyset bound. The sort's
// statement takes the bound as its date or its amount.
type paymentsListArgs struct {
	tenant                        pgtype.UUID
	supplier                      pgtype.UUID
	methods, statuses             []string
	from, to                      pgtype.Date
	numberPrefix, referencePrefix string
	searchSuppliers               []pgtype.UUID
	searching                     bool // a text was typed: the walk keeps the payments it matches
	cursorDate                    pgtype.Date
	cursorNum                     int64
	cursorID                      pgtype.UUID
	limit                         int32
}

// paymentsListArgsOf binds a payments list read. The first page starts at the sort's bound: above every row for a descending
// walk, below every row for an ascending one (never a NULL arm, ADR 0089 section 2); a later page, after the cursor's row.
func paymentsListArgsOf(tenantID tenant.ID, f query.PaymentFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (paymentsListArgs, error) {
	var a paymentsListArgs
	var err error
	if a.tenant, err = tenantUUID(tenantID); err != nil {
		return a, err
	}
	if a.supplier, err = optUUID(f.SupplierID); err != nil {
		return a, err
	}
	// never nil: a nil array binds as NULL and `= ANY(NULL)` would match nothing by accident
	a.methods, a.statuses = append([]string{}, f.Methods...), append([]string{}, f.Statuses...)
	a.from, a.to = civilDate(f.PaidFrom), civilDate(f.PaidTo)
	// no matched supplier binds NULL (never an empty array): the supplier arm of the search then folds away under a custom plan
	if s := f.Search; s != nil {
		a.searching, a.numberPrefix, a.referencePrefix = true, s.NumberPrefix, s.ReferencePrefix
		for _, id := range s.SupplierIDs {
			u, perr := uuid.Parse(id)
			if perr != nil {
				return a, fmt.Errorf("purchase payments: matched supplier id: %w", perr)
			}
			a.searchSuppliers = append(a.searchSuppliers, pgconv.PgUUID(u))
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
			return a, fmt.Errorf("purchase payments: parse cursor id: %w", perr)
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

// paymentWalk is the index a payments read walks (the statements' `walk` selector): the company's list, one supplier's (the supplier filter,
// idx_purchase_payments_supplier_*) or the cancelled ones (their partial index). Every other filter is a residual of the walk.
type paymentWalk string

const (
	walkCompany   paymentWalk = "all"
	walkSupplier  paymentWalk = "supplier"
	walkCancelled paymentWalk = "cancelled"
)

// walkOf is the walk a filter needs and the filters left to it as residuals: a supplier's walk when one is named, the cancelled index when
// the status filter is that status alone (the index is that filter), else the company's.
func walkOf(f query.PaymentFilter, a *paymentsListArgs) paymentWalk {
	switch {
	case f.SupplierID != "":
		return walkSupplier
	case len(f.Statuses) == 1 && f.Statuses[0] == "cancelled":
		a.statuses = []string{}
		return walkCancelled
	}
	return walkCompany
}

// hasResidual says whether any filter is left over the walk's index as a residual: a walk with none keeps every entry it reads, so it stops
// at the page; one with some reads up to the scan budget to find it.
func hasResidual(a paymentsListArgs, sort listquery.Sort) bool {
	datesResidual := sort.Key == "amount" && (a.from.Valid || a.to.Valid)
	return len(a.statuses) > 0 || len(a.methods) > 0 || a.searching || datesResidual
}

// ListPage satisfies [query.PaymentReader]: a walk of the sort's index under the list scan budget ([pagination.ScanBudget]), the filters the
// index does not serve and a typed text residual (ADR 0089; PROGRAM.md, LIST SCAN BUDGET). The walk answers keys; the rows of the page are read
// by id in the same REPEATABLE READ snapshot ([Reader.readListSnapshot]). A walk that spent its budget before the page filled answers the short page it has and the key to resume after.
func (r PaymentReader) ListPage(ctx context.Context, tenantID tenant.ID, f query.PaymentFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (query.PaymentScan, error) {
	a, err := paymentsListArgsOf(tenantID, f, sort, cursor, limit)
	if err != nil {
		return query.PaymentScan{}, err
	}
	walk := walkOf(f, &a)
	var scan query.PaymentScan
	err = r.readListSnapshot(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := walkPayments(ctx, q, sort, walk, a)
		if qerr != nil {
			return qerr
		}
		keys, stop := pagination.ResolveWalk(rows, limit, pagination.ScanBudget)
		page, qerr := paymentsByKeys(ctx, q, a.tenant, keys)
		if qerr != nil {
			return qerr
		}
		scan.Rows = page
		if stop != nil && len(keys) < limit {
			scan.Resume = stop
		}
		return nil
	})
	if err != nil {
		return query.PaymentScan{}, fmt.Errorf("purchase reader: list payments: %w", err)
	}
	return scan, nil
}

// paymentsByKeys reads the rows of the keys a walk answered, in the keys' order.
func paymentsByKeys(ctx context.Context, q *db.Queries, tenantID pgtype.UUID, keys []query.PaymentRow) ([]query.PaymentRow, error) {
	if len(keys) == 0 {
		return []query.PaymentRow{}, nil
	}
	ids := make([]pgtype.UUID, 0, len(keys))
	for _, k := range keys {
		id, err := uuid.Parse(k.ID)
		if err != nil {
			return nil, fmt.Errorf("a walk answered the id %q: %w", k.ID, err)
		}
		ids = append(ids, pgconv.PgUUID(id))
	}
	rows, err := q.ListSupplierPaymentsByIDs(ctx, db.ListSupplierPaymentsByIDsParams{TenantID: tenantID, Ids: ids})
	if err != nil {
		return nil, err
	}
	byID := make(map[string]query.PaymentRow, len(rows))
	for _, x := range rows {
		byID[idStr(x.ID)] = query.PaymentRow{ID: idStr(x.ID), Number: x.NumberSeq, SupplierID: idStr(x.SupplierID), SupplierName: x.SupplierName,
			AmountPaise: x.AmountPaise, Method: x.Method, Reference: x.Reference, PaidOn: pgconv.TimeFromPgDate(x.PaidOn),
			OnAccountPaise: x.OnAccountPaise, CreatedAt: pgconv.TimeFromPg(x.CreatedAt), CancelledAt: pgconv.TimePtrFromPg(x.CancelledAt)}
	}
	out := make([]query.PaymentRow, 0, len(keys))
	for _, k := range keys {
		// one snapshot reads the walk and the page, and a payment is never deleted: every key has its row
		if row, ok := byID[k.ID]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

// walkPayments runs the sort's walk and answers its rows as keys in the sort.
func walkPayments(ctx context.Context, q *db.Queries, sort listquery.Sort, walk paymentWalk, a paymentsListArgs) ([]pagination.WalkRow[query.PaymentRow], error) {
	budget, page := int32(pagination.ScanBudget), a.limit //nolint:gosec // G115: the budget is a constant of 1,000
	var supplier pgtype.UUID
	if walk == walkSupplier {
		supplier = a.supplier
	}
	res := hasResidual(a, sort)
	var rows []db.WalkSupplierPaymentsByDateDescRow
	var err error
	switch sort.String() {
	case "date:desc":
		rows, err = q.WalkSupplierPaymentsByDateDesc(ctx, db.WalkSupplierPaymentsByDateDescParams{ScanBudget: budget, CursorDate: a.cursorDate, CursorID: a.cursorID, Statuses: a.statuses, Methods: a.methods,
			Searching: a.searching, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, SearchSupplierIds: a.searchSuppliers, WalkTenant: a.tenant, Walk: string(walk),
			WalkSupplier: supplier, PaidFrom: a.from, PaidTo: a.to, HasResidual: res, PageSize: page})
	case "date:asc":
		var got []db.WalkSupplierPaymentsByDateAscRow
		got, err = q.WalkSupplierPaymentsByDateAsc(ctx, db.WalkSupplierPaymentsByDateAscParams{ScanBudget: budget, CursorDate: a.cursorDate, CursorID: a.cursorID, Statuses: a.statuses, Methods: a.methods,
			Searching: a.searching, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, SearchSupplierIds: a.searchSuppliers, WalkTenant: a.tenant, Walk: string(walk),
			WalkSupplier: supplier, PaidFrom: a.from, PaidTo: a.to, HasResidual: res, PageSize: page})
		rows = convertRows(got, func(x db.WalkSupplierPaymentsByDateAscRow) db.WalkSupplierPaymentsByDateDescRow {
			return db.WalkSupplierPaymentsByDateDescRow(x)
		})
	case "amount:desc":
		var got []db.WalkSupplierPaymentsByAmountDescRow
		got, err = q.WalkSupplierPaymentsByAmountDesc(ctx, db.WalkSupplierPaymentsByAmountDescParams{ScanBudget: budget, CursorNum: a.cursorNum, CursorID: a.cursorID, Statuses: a.statuses, Methods: a.methods,
			PaidFrom: a.from, PaidTo: a.to, Searching: a.searching, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, SearchSupplierIds: a.searchSuppliers, WalkTenant: a.tenant,
			Walk: string(walk), WalkSupplier: supplier, HasResidual: res, PageSize: page})
		rows = convertRows(got, func(x db.WalkSupplierPaymentsByAmountDescRow) db.WalkSupplierPaymentsByDateDescRow {
			return db.WalkSupplierPaymentsByDateDescRow(x)
		})
	case "amount:asc":
		var got []db.WalkSupplierPaymentsByAmountAscRow
		got, err = q.WalkSupplierPaymentsByAmountAsc(ctx, db.WalkSupplierPaymentsByAmountAscParams{ScanBudget: budget, CursorNum: a.cursorNum, CursorID: a.cursorID, Statuses: a.statuses, Methods: a.methods,
			PaidFrom: a.from, PaidTo: a.to, Searching: a.searching, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, SearchSupplierIds: a.searchSuppliers, WalkTenant: a.tenant,
			Walk: string(walk), WalkSupplier: supplier, HasResidual: res, PageSize: page})
		rows = convertRows(got, func(x db.WalkSupplierPaymentsByAmountAscRow) db.WalkSupplierPaymentsByDateDescRow {
			return db.WalkSupplierPaymentsByDateDescRow(x)
		})
	default:
		return nil, fmt.Errorf("purchase payments: no statement for the sort %q", sort)
	}
	if err != nil {
		return nil, err
	}
	out := make([]pagination.WalkRow[query.PaymentRow], len(rows))
	for i, x := range rows {
		out[i] = pagination.WalkRow[query.PaymentRow]{Key: query.PaymentRow{ID: idStr(x.ID), PaidOn: pgconv.TimeFromPgDate(x.PaidOn), AmountPaise: x.AmountPaise},
			Matched: x.Matched, IsLast: x.IsLast, Scanned: x.Scanned, N: x.N}
	}
	return out, nil
}
