// payment_list_pg.go — the supplier payments list (GET /purchase/payments), one statement per sort (ADR 0089).

package adapters

import (
	"context"
	"errors"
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
	suppliers                     []pgtype.UUID // the supplier filter's one, for the walk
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
	if a.supplier.Valid {
		a.suppliers = []pgtype.UUID{a.supplier}
	}
	a.from, a.to = civilDate(f.PaidFrom), civilDate(f.PaidTo)
	// no matched supplier binds NULL (never an empty array): the supplier arm of the search then folds away under a custom plan
	if s := f.Search; s != nil {
		a.numberPrefix, a.referencePrefix = s.NumberPrefix, s.ReferencePrefix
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

// paymentsRead is which statement family a payments list read runs.
type paymentsRead int

const (
	readCompany   paymentsRead = iota // the company's whole list: one walk of the sort's index
	readSuppliers                     // the payments of the suppliers named: a seek walk per supplier
	readMatching                      // a typed text: the number and reference key reads and the named suppliers' walks
)

// paymentsReadOf is the read a filter needs: a typed text first (its supplier filter is residual), then a supplier's, else the company's.
func paymentsReadOf(f query.PaymentFilter) paymentsRead {
	switch {
	case f.Search != nil:
		return readMatching
	case f.SupplierID != "":
		return readSuppliers
	}
	return readCompany
}

// ListPage satisfies [query.PaymentReader]: the read the filter needs ([paymentsReadOf]) in the sort's order, each statement served
// by its own index and none sorting a multi-page set (ADR 0089 sections 6 and 7). The statements carry their filters as arms that fold
// under a custom plan (readList plans custom). A typed text that starts more payment numbers or references than a read may hold is
// [query.ErrSearchTooBroad], counted before anything is read.
func (r PaymentReader) ListPage(ctx context.Context, tenantID tenant.ID, f query.PaymentFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) ([]query.PaymentRow, error) {
	a, err := paymentsListArgsOf(tenantID, f, sort, cursor, limit)
	if err != nil {
		return nil, err
	}
	read := paymentsReadOf(f)
	out := []query.PaymentRow{}
	err = r.readList(ctx, tenantID, func(q *db.Queries) error {
		if read == readMatching {
			matches, cerr := q.CountPaymentSearchKeys(ctx, db.CountPaymentSearchKeysParams{TenantID: a.tenant, NumberPrefix: a.numberPrefix,
				ReferencePrefix: a.referencePrefix, SupplierID: a.supplier, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to,
				ProbeLimit: int32(query.MaxSearchKeys) + 1, ScanCap: query.MaxSearchScan}) //nolint:gosec // a small constant
			if cerr != nil {
				return fmt.Errorf("count the text's matches: %w", cerr)
			}
			if int(matches.Matches) > query.MaxSearchKeys || matches.Capped {
				return query.ErrSearchTooBroad
			}
		}
		rows, qerr := listPaymentsBySort(ctx, q, read, sort, a)
		if qerr != nil {
			return qerr
		}
		for _, x := range rows {
			out = append(out, query.PaymentRow{ID: idStr(x.ID), Number: x.NumberSeq, SupplierID: idStr(x.SupplierID), SupplierName: x.SupplierName,
				AmountPaise: x.AmountPaise, Method: x.Method, Reference: x.Reference, PaidOn: pgconv.TimeFromPgDate(x.PaidOn),
				OnAccountPaise: x.OnAccountPaise, CreatedAt: pgconv.TimeFromPg(x.CreatedAt), CancelledAt: pgconv.TimePtrFromPg(x.CancelledAt)})
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, query.ErrSearchTooBroad) {
			return nil, err
		}
		return nil, fmt.Errorf("purchase reader: list payments: %w", err)
	}
	return out, nil
}

// listPaymentsBySort runs the statement of the read and the sort; its rows are converted to the date-descending row type (every
// statement carries the same columns).
func listPaymentsBySort(ctx context.Context, q *db.Queries, read paymentsRead, sort listquery.Sort, a paymentsListArgs) ([]db.ListSupplierPaymentsByDateDescRow, error) {
	switch read {
	case readSuppliers:
		return listPaymentsOfSuppliers(ctx, q, sort, a)
	case readMatching:
		return listPaymentsMatching(ctx, q, sort, a)
	}
	return listPaymentsOfCompany(ctx, q, sort, a)
}

// listPaymentsOfCompany is the sort's statement of the family.
func listPaymentsOfCompany(ctx context.Context, q *db.Queries, sort listquery.Sort, a paymentsListArgs) ([]db.ListSupplierPaymentsByDateDescRow, error) {
	switch sort.String() {
	case "date:desc":
		return q.ListSupplierPaymentsByDateDesc(ctx, db.ListSupplierPaymentsByDateDescParams{TenantID: a.tenant, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
	case "date:asc":
		rows, err := q.ListSupplierPaymentsByDateAsc(ctx, db.ListSupplierPaymentsByDateAscParams{TenantID: a.tenant, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		return convertRows(rows, func(x db.ListSupplierPaymentsByDateAscRow) db.ListSupplierPaymentsByDateDescRow {
			return db.ListSupplierPaymentsByDateDescRow(x)
		}), err
	case "amount:desc":
		rows, err := q.ListSupplierPaymentsByAmountDesc(ctx, db.ListSupplierPaymentsByAmountDescParams{TenantID: a.tenant, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertRows(rows, func(x db.ListSupplierPaymentsByAmountDescRow) db.ListSupplierPaymentsByDateDescRow {
			return db.ListSupplierPaymentsByDateDescRow(x)
		}), err
	case "amount:asc":
		rows, err := q.ListSupplierPaymentsByAmountAsc(ctx, db.ListSupplierPaymentsByAmountAscParams{TenantID: a.tenant, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertRows(rows, func(x db.ListSupplierPaymentsByAmountAscRow) db.ListSupplierPaymentsByDateDescRow {
			return db.ListSupplierPaymentsByDateDescRow(x)
		}), err
	}
	return nil, fmt.Errorf("purchase payments: no statement for the sort %q", sort)
}

// listPaymentsOfSuppliers is the sort's statement of the family.
func listPaymentsOfSuppliers(ctx context.Context, q *db.Queries, sort listquery.Sort, a paymentsListArgs) ([]db.ListSupplierPaymentsByDateDescRow, error) {
	switch sort.String() {
	case "date:desc":
		rows, err := q.ListSupplierPaymentsOfSuppliersByDateDesc(ctx, db.ListSupplierPaymentsOfSuppliersByDateDescParams{TenantID: a.tenant, SupplierIds: a.suppliers, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		return convertRows(rows, func(x db.ListSupplierPaymentsOfSuppliersByDateDescRow) db.ListSupplierPaymentsByDateDescRow {
			return db.ListSupplierPaymentsByDateDescRow(x)
		}), err
	case "date:asc":
		rows, err := q.ListSupplierPaymentsOfSuppliersByDateAsc(ctx, db.ListSupplierPaymentsOfSuppliersByDateAscParams{TenantID: a.tenant, SupplierIds: a.suppliers, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		return convertRows(rows, func(x db.ListSupplierPaymentsOfSuppliersByDateAscRow) db.ListSupplierPaymentsByDateDescRow {
			return db.ListSupplierPaymentsByDateDescRow(x)
		}), err
	case "amount:desc":
		rows, err := q.ListSupplierPaymentsOfSuppliersByAmountDesc(ctx, db.ListSupplierPaymentsOfSuppliersByAmountDescParams{TenantID: a.tenant, SupplierIds: a.suppliers, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertRows(rows, func(x db.ListSupplierPaymentsOfSuppliersByAmountDescRow) db.ListSupplierPaymentsByDateDescRow {
			return db.ListSupplierPaymentsByDateDescRow(x)
		}), err
	case "amount:asc":
		rows, err := q.ListSupplierPaymentsOfSuppliersByAmountAsc(ctx, db.ListSupplierPaymentsOfSuppliersByAmountAscParams{TenantID: a.tenant, SupplierIds: a.suppliers, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertRows(rows, func(x db.ListSupplierPaymentsOfSuppliersByAmountAscRow) db.ListSupplierPaymentsByDateDescRow {
			return db.ListSupplierPaymentsByDateDescRow(x)
		}), err
	}
	return nil, fmt.Errorf("purchase payments: no statement for the sort %q", sort)
}

// listPaymentsMatching is the sort's statement of the family.
func listPaymentsMatching(ctx context.Context, q *db.Queries, sort listquery.Sort, a paymentsListArgs) ([]db.ListSupplierPaymentsByDateDescRow, error) {
	switch sort.String() {
	case "date:desc":
		rows, err := q.ListSupplierPaymentsMatchingByDateDesc(ctx, db.ListSupplierPaymentsMatchingByDateDescParams{TenantID: a.tenant, SearchSupplierIds: a.searchSuppliers, SupplierID: a.supplier, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, KeyLimit: int32(query.MaxSearchKeys), ScanCap: query.MaxSearchScan, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		return convertRows(rows, func(x db.ListSupplierPaymentsMatchingByDateDescRow) db.ListSupplierPaymentsByDateDescRow {
			return db.ListSupplierPaymentsByDateDescRow(x)
		}), err
	case "date:asc":
		rows, err := q.ListSupplierPaymentsMatchingByDateAsc(ctx, db.ListSupplierPaymentsMatchingByDateAscParams{TenantID: a.tenant, SearchSupplierIds: a.searchSuppliers, SupplierID: a.supplier, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, KeyLimit: int32(query.MaxSearchKeys), ScanCap: query.MaxSearchScan, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		return convertRows(rows, func(x db.ListSupplierPaymentsMatchingByDateAscRow) db.ListSupplierPaymentsByDateDescRow {
			return db.ListSupplierPaymentsByDateDescRow(x)
		}), err
	case "amount:desc":
		rows, err := q.ListSupplierPaymentsMatchingByAmountDesc(ctx, db.ListSupplierPaymentsMatchingByAmountDescParams{TenantID: a.tenant, SearchSupplierIds: a.searchSuppliers, SupplierID: a.supplier, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, KeyLimit: int32(query.MaxSearchKeys), ScanCap: query.MaxSearchScan, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertRows(rows, func(x db.ListSupplierPaymentsMatchingByAmountDescRow) db.ListSupplierPaymentsByDateDescRow {
			return db.ListSupplierPaymentsByDateDescRow(x)
		}), err
	case "amount:asc":
		rows, err := q.ListSupplierPaymentsMatchingByAmountAsc(ctx, db.ListSupplierPaymentsMatchingByAmountAscParams{TenantID: a.tenant, SearchSupplierIds: a.searchSuppliers, SupplierID: a.supplier, NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, KeyLimit: int32(query.MaxSearchKeys), ScanCap: query.MaxSearchScan, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		return convertRows(rows, func(x db.ListSupplierPaymentsMatchingByAmountAscRow) db.ListSupplierPaymentsByDateDescRow {
			return db.ListSupplierPaymentsByDateDescRow(x)
		}), err
	}
	return nil, fmt.Errorf("purchase payments: no statement for the sort %q", sort)
}
