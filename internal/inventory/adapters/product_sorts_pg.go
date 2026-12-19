package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// ListProductsSorted satisfies [query.ProductSortReader]: a budgeted walk of the sort's index answers the keys,
// then one statement reads those medicines, in one snapshot.
func (r *ProductReader) ListProductsSorted(ctx context.Context, tenantID tenant.ID, filter query.ProductListFilter, w batch.SaleWindow, sort listquery.Sort, cursor pagination.Cursor, limit int) (query.ProductScan, error) {
	var none query.ProductScan
	a, err := productWalkArgsOf(tenantID, filter, w, sort, cursor)
	if err != nil {
		return none, err
	}
	var scan query.ProductScan
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		keys, resume, werr := walkProducts(ctx, q, sort, cursor, a, limit)
		if werr != nil {
			return werr
		}
		rows, serr := sortedProducts(ctx, q, a, keys)
		scan = query.ProductScan{Rows: rows, Resume: resume}
		return serr
	})
	if err != nil {
		return none, err
	}
	return scan, nil
}

// productWalkArgs are a walk's parameters: the filters, the cursor to read after and whether any filter is on.
type productWalkArgs struct {
	filter     db.ListProductStockPageParams
	tenant     pgtype.UUID
	cursorID   pgtype.UUID
	cursorText string
	cursorNum  int64
	cursorDate pgtype.Date
	residual   bool
}

func productWalkArgsOf(tenantID tenant.ID, filter query.ProductListFilter, w batch.SaleWindow, sort listquery.Sort, c pagination.Cursor) (productWalkArgs, error) {
	a := productWalkArgs{
		cursorID:   pgconv.PgUUID(uuid.Max),
		cursorNum:  pagination.FirstPageNum(sort.Desc()),
		cursorDate: pgconv.PgDateBeforeAll(),
	}
	if !sort.Desc() {
		a.cursorID = pgconv.PgUUID(uuid.Nil)
	}
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return a, fmt.Errorf("product reader: parse tenant id: %w", err)
	}
	a.tenant = pgconv.PgUUID(tid)
	if a.filter, err = stockFilterArgs(filter, w); err != nil {
		return a, err
	}
	a.residual = filtersRows(a.filter)
	return a, a.readAfter(c)
}

// filtersRows reports whether any filter can turn a walked medicine away.
func filtersRows(f db.ListProductStockPageParams) bool {
	return !f.IncludeActive || !f.IncludeInactive || f.Search != "" || f.Categories != nil ||
		f.DosageForms != nil || f.Manufacturers != nil || f.ScheduleIds != nil || f.GstRateIds != nil ||
		f.HsnPrefix != "" || f.OwnBrand || f.OutOfStock || f.LowStock || f.ExpiringFilter || f.Quarantined || f.Missing != ""
}

// readAfter moves the walk past the cursor's medicine; an empty cursor leaves it at the start.
func (a *productWalkArgs) readAfter(c pagination.Cursor) error {
	if c.ID == "" {
		return nil
	}
	id, err := uuid.Parse(c.ID)
	if err != nil {
		return fmt.Errorf("product reader: parse cursor id: %w", err)
	}
	a.cursorID = pgconv.PgUUID(id)
	if c.Text != nil {
		a.cursorText = *c.Text
	}
	if c.Num != nil {
		a.cursorNum = *c.Num
	}
	if !c.SortValue.IsZero() {
		a.cursorDate = pgconv.PgDate(c.SortValue)
	}
	return nil
}

// walkProducts runs the sort's walk. The nearest expiry order is two segments, the medicines with an expiry
// ahead and then those without.
func walkProducts(ctx context.Context, q *db.Queries, sort listquery.Sort, c pagination.Cursor, a productWalkArgs, limit int) ([]query.ProductKey, *pagination.Cursor, error) {
	switch sort.String() {
	case "name:asc":
		return runWalk(sort, limit, func(budget, page int32) ([]pagination.WalkRow[query.ProductKey], error) {
			rows, err := walkProductsByName(ctx, q, a, budget, page)
			return nameWalkRows(rows), err
		}, nil)
	case "on_hand:desc":
		return runWalk(sort, limit, func(budget, page int32) ([]pagination.WalkRow[query.ProductKey], error) {
			rows, err := q.WalkProductsByOnHandDesc(ctx, factsWalk(a, budget, page))
			return factsWalkRows(rows), err
		}, nil)
	case "on_hand:asc":
		return runWalk(sort, limit, func(budget, page int32) ([]pagination.WalkRow[query.ProductKey], error) {
			rows, err := q.WalkProductsByOnHandAsc(ctx, db.WalkProductsByOnHandAscParams(factsWalk(a, budget, page)))
			return factsWalkRows(converted(rows, func(x db.WalkProductsByOnHandAscRow) db.WalkProductsByOnHandDescRow {
				return db.WalkProductsByOnHandDescRow(x)
			})), err
		}, nil)
	case "stock_value:desc":
		return runWalk(sort, limit, func(budget, page int32) ([]pagination.WalkRow[query.ProductKey], error) {
			rows, err := q.WalkProductsByStockValueDesc(ctx, db.WalkProductsByStockValueDescParams(factsWalk(a, budget, page)))
			return factsWalkRows(converted(rows, func(x db.WalkProductsByStockValueDescRow) db.WalkProductsByOnHandDescRow {
				return db.WalkProductsByOnHandDescRow(x)
			})), err
		}, nil)
	case "nearest_expiry:asc":
		var valued, unvalued walkSegment[query.ProductKey]
		rest := a
		if !c.Null {
			valued = func(budget, page int32) ([]pagination.WalkRow[query.ProductKey], error) {
				rows, err := walkProductsByExpiry(ctx, q, walkPast(a), budget, page)
				return factsWalkRows(converted(rows, func(x db.WalkProductsByNearestExpiryAscRow) db.WalkProductsByOnHandDescRow {
					return db.WalkProductsByOnHandDescRow(x)
				})), err
			}
			rest.cursorID = pgconv.PgUUID(uuid.Nil) // the second segment starts at its first medicine
		}
		if !a.filter.ExpiringFilter {
			unvalued = func(budget, page int32) ([]pagination.WalkRow[query.ProductKey], error) {
				rows, err := walkProductsWithoutExpiry(ctx, q, walkPast(rest), budget, page)
				return factsWalkRows(converted(rows, func(x db.WalkProductsByNearestExpiryNullsAscRow) db.WalkProductsByOnHandDescRow {
					return db.WalkProductsByOnHandDescRow(x)
				})), err
			}
		}
		return runWalk(sort, limit, valued, unvalued)
	default:
		return nil, nil, fmt.Errorf("product reader: no statement for the sort %q", sort)
	}
}

// walkPast is a for a walk whose statement turns medicines away with no filter on, so that the steps are limited by
// the scan budget and not by the page.
func walkPast(a productWalkArgs) productWalkArgs {
	a.residual = true
	return a
}

// converted is rows as another row type of the same shape.
func converted[From, To any](rows []From, to func(From) To) []To { // arch-test:bare-any-generic — pure helper over sqlc's per-statement row types.
	out := make([]To, len(rows))
	for i, x := range rows {
		out[i] = to(x)
	}
	return out
}

func nameWalkRows(rows []db.WalkProductsByNameAscRow) []pagination.WalkRow[query.ProductKey] {
	return converted(rows, func(x db.WalkProductsByNameAscRow) pagination.WalkRow[query.ProductKey] {
		return pagination.WalkRow[query.ProductKey]{
			Key:     query.ProductKey{ID: idString(x.ID), NameKey: x.NameKey},
			Matched: x.Matched, IsLast: x.IsLast, Scanned: x.Scanned, N: x.N,
		}
	})
}

func factsWalkRows(rows []db.WalkProductsByOnHandDescRow) []pagination.WalkRow[query.ProductKey] {
	return converted(rows, func(x db.WalkProductsByOnHandDescRow) pagination.WalkRow[query.ProductKey] {
		return pagination.WalkRow[query.ProductKey]{
			Key: query.ProductKey{
				ID: idString(x.ID), OnHand: x.OnHand,
				NearestExpiry: pgconv.TimeFromPgDate(x.NearestExpiry), StockValue: x.StockValuePaise,
			},
			Matched: x.Matched, IsLast: x.IsLast, Scanned: x.Scanned, N: x.N,
		}
	})
}

// sortedProducts are the keys' medicines in the keys' order.
func sortedProducts(ctx context.Context, q *db.Queries, a productWalkArgs, keys []query.ProductKey) ([]query.SortedProduct, error) {
	out := []query.SortedProduct{}
	if len(keys) == 0 {
		return out, nil
	}
	want := make([]string, len(keys))
	for i, k := range keys {
		want[i] = k.ID
	}
	ids, err := pgconv.ParseUUIDs("product id", want)
	if err != nil {
		return nil, fmt.Errorf("product reader: %w", err)
	}
	rows, err := q.ListProductStockByIDs(ctx, db.ListProductStockByIDsParams{TenantID: a.tenant, MinSellable: a.filter.MinSellable, Ids: ids})
	if err != nil {
		return nil, fmt.Errorf("product reader: sorted rows: %w", err)
	}
	views := make(map[string]query.ProductView, len(rows))
	for _, row := range rows {
		v := productStockRowToView(db.ListProductStockPageRow(row))
		views[v.ID] = v
	}
	for _, k := range keys {
		if v, ok := views[k.ID]; ok {
			out = append(out, query.SortedProduct{View: v, Key: k})
		}
	}
	return out, nil
}

// walkProductsByName reads the name order.
func walkProductsByName(ctx context.Context, q *db.Queries, a productWalkArgs, budget, page int32) ([]db.WalkProductsByNameAscRow, error) {
	rows, err := q.WalkProductsByNameAsc(ctx, db.WalkProductsByNameAscParams{
		CursorText:      a.cursorText,
		ScanBudget:      budget,
		CursorID:        a.cursorID,
		IncludeActive:   a.filter.IncludeActive,
		IncludeInactive: a.filter.IncludeInactive,
		Search:          a.filter.Search,
		Categories:      a.filter.Categories,
		DosageForms:     a.filter.DosageForms,
		Manufacturers:   a.filter.Manufacturers,
		ScheduleIds:     a.filter.ScheduleIds,
		GstRateIds:      a.filter.GstRateIds,
		HsnPrefix:       a.filter.HsnPrefix,
		OwnBrand:        a.filter.OwnBrand,
		OutOfStock:      a.filter.OutOfStock,
		MinSellable:     a.filter.MinSellable,
		LowStock:        a.filter.LowStock,
		ExpiringFilter:  a.filter.ExpiringFilter,
		ExpiringUpper:   a.filter.ExpiringUpper,
		Quarantined:     a.filter.Quarantined,
		Missing:         a.filter.Missing,
		WalkTenant:      a.tenant,
		HasResidual:     a.residual,
		PageSize:        page,
	})
	if err != nil {
		return nil, fmt.Errorf("product reader: walk: %w", err)
	}
	return rows, nil
}

// walkProductsWithoutExpiry reads the medicines with no expiry ahead.
func walkProductsWithoutExpiry(ctx context.Context, q *db.Queries, a productWalkArgs, budget, page int32) ([]db.WalkProductsByNearestExpiryNullsAscRow, error) {
	rows, err := q.WalkProductsByNearestExpiryNullsAsc(ctx, db.WalkProductsByNearestExpiryNullsAscParams{
		ScanBudget:      budget,
		CursorID:        a.cursorID,
		IncludeActive:   a.filter.IncludeActive,
		IncludeInactive: a.filter.IncludeInactive,
		Search:          a.filter.Search,
		Categories:      a.filter.Categories,
		DosageForms:     a.filter.DosageForms,
		Manufacturers:   a.filter.Manufacturers,
		ScheduleIds:     a.filter.ScheduleIds,
		GstRateIds:      a.filter.GstRateIds,
		HsnPrefix:       a.filter.HsnPrefix,
		OwnBrand:        a.filter.OwnBrand,
		OutOfStock:      a.filter.OutOfStock,
		MinSellable:     a.filter.MinSellable,
		LowStock:        a.filter.LowStock,
		ExpiringFilter:  a.filter.ExpiringFilter,
		ExpiringUpper:   a.filter.ExpiringUpper,
		Quarantined:     a.filter.Quarantined,
		Missing:         a.filter.Missing,
		WalkTenant:      a.tenant,
		HasResidual:     a.residual,
		PageSize:        page,
	})
	if err != nil {
		return nil, fmt.Errorf("product reader: walk: %w", err)
	}
	return rows, nil
}

// factsWalk is the on hand (descending) walk's parameters; the other walks over a figure take the same ones.
func factsWalk(a productWalkArgs, budget, page int32) db.WalkProductsByOnHandDescParams {
	return db.WalkProductsByOnHandDescParams{
		CursorNum:       a.cursorNum,
		ScanBudget:      budget,
		CursorID:        a.cursorID,
		IncludeActive:   a.filter.IncludeActive,
		IncludeInactive: a.filter.IncludeInactive,
		Search:          a.filter.Search,
		Categories:      a.filter.Categories,
		DosageForms:     a.filter.DosageForms,
		Manufacturers:   a.filter.Manufacturers,
		ScheduleIds:     a.filter.ScheduleIds,
		GstRateIds:      a.filter.GstRateIds,
		HsnPrefix:       a.filter.HsnPrefix,
		OwnBrand:        a.filter.OwnBrand,
		OutOfStock:      a.filter.OutOfStock,
		MinSellable:     a.filter.MinSellable,
		LowStock:        a.filter.LowStock,
		ExpiringFilter:  a.filter.ExpiringFilter,
		ExpiringUpper:   a.filter.ExpiringUpper,
		Quarantined:     a.filter.Quarantined,
		Missing:         a.filter.Missing,
		WalkTenant:      a.tenant,
		HasResidual:     a.residual,
		PageSize:        page,
	}
}

// walkProductsByExpiry reads the medicines with an expiry ahead, soonest first.
func walkProductsByExpiry(ctx context.Context, q *db.Queries, a productWalkArgs, budget, page int32) ([]db.WalkProductsByNearestExpiryAscRow, error) {
	rows, err := q.WalkProductsByNearestExpiryAsc(ctx, db.WalkProductsByNearestExpiryAscParams{
		CursorDate:      a.cursorDate,
		ScanBudget:      budget,
		CursorID:        a.cursorID,
		IncludeActive:   a.filter.IncludeActive,
		IncludeInactive: a.filter.IncludeInactive,
		Search:          a.filter.Search,
		Categories:      a.filter.Categories,
		DosageForms:     a.filter.DosageForms,
		Manufacturers:   a.filter.Manufacturers,
		ScheduleIds:     a.filter.ScheduleIds,
		GstRateIds:      a.filter.GstRateIds,
		HsnPrefix:       a.filter.HsnPrefix,
		OwnBrand:        a.filter.OwnBrand,
		OutOfStock:      a.filter.OutOfStock,
		MinSellable:     a.filter.MinSellable,
		LowStock:        a.filter.LowStock,
		ExpiringFilter:  a.filter.ExpiringFilter,
		ExpiringUpper:   a.filter.ExpiringUpper,
		Quarantined:     a.filter.Quarantined,
		Missing:         a.filter.Missing,
		WalkTenant:      a.tenant,
		HasResidual:     a.residual,
		PageSize:        page,
	})
	if err != nil {
		return nil, fmt.Errorf("product reader: walk: %w", err)
	}
	return rows, nil
}
