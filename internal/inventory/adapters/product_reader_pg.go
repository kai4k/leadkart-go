package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/lifecycle"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// ProductReader is the pgx/sqlc-backed [query.ProductReader]: the product
// screens' read model. Each method is ONE statement that returns the product
// rows together with their stock totals (a lateral aggregate over the
// product's batches), so a page of N products costs one query, not N+1.
// Tenant-scoped via TxScopeTenant: every read opens its tx with
// WithinTxPgxTenant (ProductPrices joins its caller's, when there is one) and the explicit tenantID (ADR 0062), so RLS filters both
// tables to the caller's tenant.
type ProductReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewProductReader constructs a ProductReader.
func NewProductReader(pool *pgxpool.Pool, tx *pg.Transactor) *ProductReader {
	return &ProductReader{tx: tx, q: db.New(pool)}
}

var (
	_ query.ProductReader      = (*ProductReader)(nil)
	_ query.ProductPriceReader = (*ProductReader)(nil)
)

// ProductPrices satisfies [query.ProductPriceReader]: one statement for every product of a quote.
func (r *ProductReader) ProductPrices(ctx context.Context, tenantID tenancy.ID, ids []string, minSellable time.Time) ([]query.ProductPrice, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	pids := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		p, perr := pgconv.ParseUUID("product id", id)
		if perr != nil {
			return nil, perr
		}
		pids = append(pids, p)
	}
	var out []query.ProductPrice
	// Joins: an order confirm and a quotation write ask while holding locks on their own connection.
	err = r.tx.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListProductPrices(ctx, db.ListProductPricesParams{TenantID: tid, Ids: pids, MinSellable: pgconv.PgDate(minSellable)})
		if qerr != nil {
			return fmt.Errorf("product reader: prices: %w", qerr)
		}
		for _, row := range rows {
			p := query.ProductPrice{
				ProductID: uuid.UUID(row.ID.Bytes).String(), SKU: row.Sku, Name: row.Name, Active: row.IsActive,
				MrpPaise: row.MrpPaise, MRPMissing: row.MrpMissing, DefaultSaleRatePaise: row.DefaultSaleRatePaise,
				GstRateBps: derefInt32(row.GstRateBps), GSTRateSet: row.GstRateBps != nil, HSN: derefText(row.HsnCode),
				ScheduleClassID: uuidString(row.DrugScheduleClassID),
			}
			if row.MrpMissing {
				p.MRPMissingBatch = query.BatchRef{ID: row.NoMrpBatchID, Number: row.NoMrpBatchNumber}
			}
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

// GetProduct satisfies [query.ProductReader].
func (r *ProductReader) GetProduct(ctx context.Context, tenantID tenancy.ID, id product.ID, w batch.SaleWindow) (query.ProductView, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return query.ProductView{}, fmt.Errorf("product reader: parse id %q: %w", id, err)
	}
	var out query.ProductView
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetProductStockByID(ctx, db.GetProductStockByIDParams{
			ID:          pgconv.PgUUID(uid),
			MinSellable: pgconv.PgDate(w.MinSellable),
		})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return product.ErrNotFound
			}
			return fmt.Errorf("product reader: get: %w", qerr)
		}
		// The two statements select the same columns; one mapper serves both.
		out = productStockRowToView(db.ListProductStockPageRow(row))
		return nil
	})
	if err != nil {
		return query.ProductView{}, err
	}
	return out, nil
}

// ListProducts satisfies [query.ProductReader]. An empty cursor maps to the
// sentinel MAX values so the keyset predicate matches every row.
func (r *ProductReader) ListProducts(ctx context.Context, tenantID tenancy.ID, filter query.ProductListFilter, w batch.SaleWindow, cursor pagination.Cursor, limit int) ([]query.ProductView, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("product reader: parse tenant id: %w", err)
	}
	cursorCreatedAt, cursorID := pagination.FirstPageSortValue(), uuid.Max
	if cursor.ID != "" {
		uid, perr := uuid.Parse(cursor.ID)
		if perr != nil {
			return nil, fmt.Errorf("product reader: parse cursor id: %w", perr)
		}
		cursorCreatedAt, cursorID = cursor.SortValue, uid
	}
	params, err := stockFilterArgs(filter, w)
	if err != nil {
		return nil, err
	}
	params.TenantID = pgconv.PgUUID(tid)
	params.CursorCreatedAt = pgconv.PgRequiredTimestamp(cursorCreatedAt)
	params.CursorID = pgconv.PgUUID(cursorID)
	params.Limit = int32(limit) //nolint:gosec // limit is a clamped page size + 1 (at most 201)
	out := []query.ProductView{}
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListProductStockPage(ctx, params)
		if qerr != nil {
			return fmt.Errorf("product reader: list: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, productStockRowToView(row))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CountProducts satisfies [query.ProductReader]: the matches of the filters, at most limit.
func (r *ProductReader) CountProducts(ctx context.Context, tenantID tenancy.ID, filter query.ProductListFilter, w batch.SaleWindow, limit int) (int, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return 0, fmt.Errorf("product reader: parse tenant id: %w", err)
	}
	p, err := stockFilterArgs(filter, w)
	if err != nil {
		return 0, err
	}
	params := db.CountProductsCappedParams{
		TenantID: pgconv.PgUUID(tid), RowCap: int32(limit), //nolint:gosec // limit is the export's row cap + 1
		MinSellable: p.MinSellable, IncludeActive: p.IncludeActive, IncludeInactive: p.IncludeInactive,
		Search: p.Search, Categories: p.Categories, DosageForms: p.DosageForms, Manufacturers: p.Manufacturers,
		ScheduleIds: p.ScheduleIds, GstRateIds: p.GstRateIds, HsnPrefix: p.HsnPrefix, OutOfStock: p.OutOfStock,
		OwnBrand: p.OwnBrand, LowStock: p.LowStock, Quarantined: p.Quarantined, Missing: p.Missing,
		ExpiringFilter: p.ExpiringFilter, ExpiringUpper: p.ExpiringUpper,
	}
	var n int64
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		n, qerr = r.q.WithTx(tx).CountProductsCapped(ctx, params)
		if qerr != nil {
			return fmt.Errorf("product reader: count: %w", qerr)
		}
		return nil
	})
	return int(n), err
}

// productStockRowToView maps one read-model row to the app-layer View.
func productStockRowToView(row db.ListProductStockPageRow) query.ProductView {
	category := row.ProductCategory
	if category == "" {
		category = product.ProductCategoryDefault
	}
	v := query.ProductView{
		ID:           pgconv.UUIDFromPg(row.ID).String(),
		TenantID:     pgconv.UUIDFromPg(row.TenantID).String(),
		SKU:          row.Sku,
		Name:         row.Name,
		DosageForm:   derefText(row.DosageForm),
		PackSize:     derefText(row.PackSize),
		HSNCode:      derefText(row.HsnCode),
		GSTRateBps:   intOrNil(row.GstRateBps),
		OwnBrand:     row.OwnBrand,
		Manufacturer: row.Manufacturer,
		IsActive:     row.IsActive,
		CreatedAt:    pgconv.TimeFromPg(row.CreatedAt),
		UpdatedAt:    pgconv.TimeFromPg(row.UpdatedAt),

		ProductCategory:          category,
		ReorderLevel:             int(row.ReorderLevel),
		ExpiryAlertThresholdDays: int(row.ExpiryAlertThresholdDays),

		GSTRateID:            uuidString(row.GstRateID),
		DefaultSaleRatePaise: row.DefaultSaleRatePaise,
		GenericName:          row.GenericName,
		Composition:          row.Composition,
		StorageCondition:     row.StorageCondition,
		DrugScheduleClassID:  uuidString(row.DrugScheduleClassID),

		StockOnHand:      row.StockOnHand,
		StockReserved:    row.StockReserved,
		StockAvailable:   row.StockAvailable,
		StockUnsellable:  row.StockUnsellable,
		StockQuarantined: row.StockQuarantined,
	}
	if row.EarliestExpiry.Valid {
		earliest := pgconv.TimeFromPgDate(row.EarliestExpiry)
		v.EarliestExpiry = &earliest
	}
	return v
}

// CountByStatus satisfies [query.ProductReader]: the product list's status chips, one grouped read.
func (r *ProductReader) CountByStatus(ctx context.Context, tenantID tenancy.ID) (lifecycle.Counts, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return lifecycle.Counts{}, fmt.Errorf("product reader: parse tenant id: %w", err)
	}
	var out lifecycle.Counts
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).CountProductsByStatus(ctx, pgconv.PgUUID(tid))
		if qerr != nil {
			return fmt.Errorf("product reader: count by status: %w", qerr)
		}
		out = lifecycle.Counts{Active: int(row.Active), Inactive: int(row.Inactive)}
		return nil
	})
	return out, err
}

// derefInt32 is the value of an optional int column: 0 when NULL (the caller keeps the NULL apart).
func derefInt32(p *int32) int32 {
	if p == nil {
		return 0
	}
	return *p
}

// stockFilterArgs are the list's filters as the stock statements take them; the caller adds the tenant and the
// cursor.
func stockFilterArgs(filter query.ProductListFilter, w batch.SaleWindow) (db.ListProductStockPageParams, error) {
	var none db.ListProductStockPageParams
	// "Expiring within n days" is a window on the LAST SELLABLE day, not on the
	// printed expiry: a batch qualifies when it is still sellable and its last
	// sellable day is on or before today + n (common/expiry.LatestExpiryBy).
	expiringFilter := filter.ExpiringWithinDays != nil && *filter.ExpiringWithinDays >= 0
	expiringUpper := w.MinSellable
	if expiringFilter {
		expiringUpper = expiry.LatestExpiryBy(w.Today.AddDate(0, 0, *filter.ExpiringWithinDays), w.StopMonthsBefore)
	}

	// A nil list binds as NULL, which is the filter being off.
	var scheduleIDs, gstRateIDs []pgtype.UUID
	var err error
	if filter.ScheduleClassIDs != nil {
		if scheduleIDs, err = pgconv.ParseUUIDs("drug schedule id", filter.ScheduleClassIDs); err != nil {
			return none, fmt.Errorf("product reader: %w", err)
		}
	}
	if filter.GSTRateIDs != nil {
		if gstRateIDs, err = pgconv.ParseUUIDs("gst rate id", filter.GSTRateIDs); err != nil {
			return none, fmt.Errorf("product reader: %w", err)
		}
	}
	return db.ListProductStockPageParams{
		MinSellable:     pgconv.PgDate(w.MinSellable),
		IncludeActive:   filter.Status.IncludesActive(),
		IncludeInactive: filter.Status.IncludesInactive(),
		Search:          filter.Search,
		Categories:      filter.Categories,
		DosageForms:     filter.DosageForms,
		Manufacturers:   filter.Manufacturers,
		ScheduleIds:     scheduleIDs,
		GstRateIds:      gstRateIDs,
		HsnPrefix:       filter.HSNPrefix,
		OutOfStock:      filter.OutOfStock,
		OwnBrand:        filter.OwnBrand,
		LowStock:        filter.LowStock,
		Quarantined:     filter.Quarantined,
		Missing:         filter.Missing,
		ExpiringFilter:  expiringFilter,
		ExpiringUpper:   pgconv.PgDate(expiringUpper),
	}, nil
}
