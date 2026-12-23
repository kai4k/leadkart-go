package adapters

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// ProductRepository is the pgx/sqlc-backed [product.Repository].
// Tenant-scoped via TxScopeTenant; RLS filters rows by app.tenant_id GUC.
// Domain↔row mapping is in this package; SQL lives in *db.Queries.
type ProductRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewProductRepository constructs a ProductRepository.
func NewProductRepository(pool *pgxpool.Pool, tx *pg.Transactor) *ProductRepository {
	return &ProductRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [product.Repository]. Joins surrounding UoW tx when
// present; GUC bound from p.TenantID() (ADR 0062).
func (r *ProductRepository) Add(ctx context.Context, p *product.Product) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, p)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(p.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, p)
	})
}

func (r *ProductRepository) addOnTx(ctx context.Context, tx pgx.Tx, p *product.Product) error {
	q := r.q.WithTx(tx)
	if err := insertProductRow(ctx, q, p); err != nil {
		return err
	}
	ids, err := pgconv.ParseUUIDs("product id", []string{p.ID().String()})
	if err != nil {
		return fmt.Errorf("product repo: %w", err)
	}
	tid, err := pgconv.ParseUUID("tenant id", p.TenantID().String())
	if err != nil {
		return fmt.Errorf("product repo: %w", err)
	}
	if err := writeFirstStockFacts(ctx, q, tid, ids); err != nil {
		return err
	}
	return drainProductEvents(ctx, tx, p)
}

// UpdateByID satisfies [product.Repository] (TDL UpdateFn pattern).
// GUC bound from tenantID (ADR 0062).
func (r *ProductRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id product.ID, updateFn func(*product.Product) (bool, error)) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOnTx(ctx, tx, id, updateFn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, id, updateFn)
	})
}

func (r *ProductRepository) updateOnTx(ctx context.Context, tx pgx.Tx, id product.ID, updateFn func(*product.Product) (bool, error)) error {
	q := r.q.WithTx(tx)
	p, err := loadProductForUpdate(ctx, q, id)
	if err != nil {
		return err
	}
	shouldPersist, err := updateFn(p)
	if err != nil {
		return err
	}
	if !shouldPersist {
		return nil
	}
	if err := persistProductState(ctx, q, p); err != nil {
		return err
	}
	return drainProductEvents(ctx, tx, p)
}

// GetByID satisfies [product.Repository]. GUC bound from tenantID (ADR 0062).
func (r *ProductRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id product.ID) (*product.Product, error) {
	var out *product.Product
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		got, err := loadProduct(ctx, q, id)
		if err != nil {
			return err
		}
		out = got
		return nil
	}
	// Inside a surrounding UoW tx (AddBatchHandler), read through it: a second
	// pooled connection taken while the caller holds one deadlocks the pool once
	// the concurrent callers reach the pool size.
	var err error
	if tx, ok := pg.TxFromContext(ctx); ok {
		err = run(ctx, tx)
	} else {
		err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListPage satisfies [product.Repository]. Keyset paginated (ADR 0038);
// empty cursor maps to sentinel MAX values so the predicate matches all rows.
func (r *ProductRepository) ListPage(ctx context.Context, tenantID tenancy.ID, filter product.ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*product.Product], error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return pagination.Page[*product.Product]{}, fmt.Errorf("product repo: parse tenant id: %w", err)
	}

	// Empty cursor (first page) uses sentinel values so the keyset
	// predicate matches every row.
	cursorCreatedAt := pgconv.PgRequiredTimestamp(pagination.FirstPageSortValue())
	var cursorID pgtype.UUID
	cursorID = pgconv.PgUUID(uuid.Max)
	if cursor.ID != "" {
		cursorCreatedAt = pgconv.PgRequiredTimestamp(cursor.SortValue)
		uid, perr := uuid.Parse(cursor.ID)
		if perr != nil {
			return pagination.Page[*product.Product]{}, fmt.Errorf("product repo: parse cursor id: %w", perr)
		}
		cursorID = pgconv.PgUUID(uid)
	}

	var out []*product.Product
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListProductsByTenantPage(ctx, db.ListProductsByTenantPageParams{
			TenantID:        pgconv.PgUUID(tid),
			CursorCreatedAt: cursorCreatedAt,
			CursorID:        cursorID,
			ActiveOnly:      filter.ActiveOnly,
			Search:          filter.Search,
			//nolint:gosec // pageSize is clamped to MaxPageSize (200) by ClampPageSize
			Limit: int32(pageSize + 1),
		})
		if err != nil {
			return fmt.Errorf("product repo: list page: %w", err)
		}
		for _, row := range rows {
			p, perr := rowToProduct(row)
			if perr != nil {
				return perr
			}
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		return pagination.Page[*product.Product]{}, err
	}
	page, err := pagination.BuildPage(out, pageSize, pagination.BindTenant(pagination.ListInventoryProducts, tenantID), func(p *product.Product) pagination.Cursor {
		return pagination.Cursor{SortValue: p.CreatedAt(), ID: p.ID().String()}
	})
	if err != nil {
		return pagination.Page[*product.Product]{}, err
	}
	if page.Items == nil {
		page.Items = []*product.Product{}
	}
	return page, nil
}

// ----- Helpers ---------------------------------------------------------------

func loadProductForUpdate(ctx context.Context, q *db.Queries, id product.ID) (*product.Product, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("product repo: parse id %q: %w", id, err)
	}
	row, err := q.GetProductByIDForUpdate(ctx, pgconv.PgUUID(uid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, product.ErrNotFound
		}
		return nil, fmt.Errorf("product repo: lock by id: %w", err)
	}
	return rowToProduct(db.InventoryProduct(row))
}

func loadProduct(ctx context.Context, q *db.Queries, id product.ID) (*product.Product, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("product repo: parse id %q: %w", id, err)
	}
	row, err := q.GetProductByID(ctx, pgconv.PgUUID(uid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, product.ErrNotFound
		}
		return nil, fmt.Errorf("product repo: get by id: %w", err)
	}
	return rowToProduct(row)
}

func insertProductRow(ctx context.Context, q *db.Queries, p *product.Product) error {
	pid, err := uuid.Parse(p.ID().String())
	if err != nil {
		return fmt.Errorf("product repo: parse id: %w", err)
	}
	tid, err := uuid.Parse(p.TenantID().String())
	if err != nil {
		return fmt.Errorf("product repo: parse tenant id: %w", err)
	}
	// A SKU never frees up. Look the holder up first so an inactive one is told apart; the unique index
	// stays the backstop for a concurrent create (reported as the plain [product.ErrSKUTaken]).
	holders, herr := q.GetProductSkuHolderActive(ctx, db.GetProductSkuHolderActiveParams{TenantID: pgconv.PgUUID(tid), Sku: p.SKU()})
	if herr != nil {
		return fmt.Errorf("product repo: sku holder: %w", herr)
	}
	if len(holders) > 0 {
		if holders[0] {
			return product.ErrSKUTaken
		}
		return product.ErrSKUTakenByInactive
	}
	importID, sourceKey := originColumns(p.Origin())
	err = q.InsertProduct(ctx, db.InsertProductParams{
		ID:                    pgconv.PgUUID(pid),
		TenantID:              pgconv.PgUUID(tid),
		Sku:                   p.SKU(),
		Name:                  p.Name(),
		DosageForm:            pgconv.ZeroToNil(p.DosageForm()),
		PackSize:              pgconv.ZeroToNil(p.PackSize()),
		HsnCode:               pgconv.ZeroToNil(p.HSNCode()),
		GstRateBps:            gstRateColumn(p),
		OwnBrand:              p.OwnBrand(),
		CreatedByMembershipID: optionalUUID(p.CreatedBy().String()),
		OperatorPersonID:      pgconv.PgUUIDOrNull(p.OperatorPersonID()),
		Manufacturer:          p.Manufacturer(),
		IsActive:              p.IsActive(),
		CreatedAt:             pgconv.PgRequiredTimestamp(p.CreatedAt()),
		UpdatedAt:             pgconv.PgRequiredTimestamp(p.UpdatedAt()),
		//nolint:gosec // bounded by aggregate invariant (>= 0)
		ReorderLevel: int32(p.ReorderLevel()),
		//nolint:gosec // bounded by aggregate invariant (>= 0)
		ExpiryAlertThresholdDays: int32(p.ExpiryAlertThresholdDays()),
		ProductCategory:          p.ProductCategory(),
		GstRateID:                optionalUUID(p.GSTRateID()),
		DefaultSaleRatePaise:     p.DefaultSaleRatePaise(),
		GenericName:              p.GenericName(),
		Composition:              p.Composition(),
		StorageCondition:         p.StorageCondition(),
		DrugScheduleClassID:      optionalUUID(p.DrugScheduleClassID()),
		ImportID:                 importID,
		SourceKey:                sourceKey,
	})
	if err != nil {
		if isSourceKeyViolation(err) {
			return product.ErrSourceKeyTaken
		}
		if isSKUUniqueViolation(err) {
			return product.ErrSKUTaken
		}
		return fmt.Errorf("product repo: insert: %w", err)
	}
	return nil
}

func persistProductState(ctx context.Context, q *db.Queries, p *product.Product) error {
	arg, err := productUpdateParams(p)
	if err != nil {
		return err
	}
	err = q.UpdateProduct(ctx, arg)
	if err != nil {
		if isSKUUniqueViolation(err) {
			return product.ErrSKUTaken
		}
		return fmt.Errorf("product repo: update: %w", err)
	}
	return nil
}

// productUpdateParams is the whole state of p as the UPDATE writes it.
func productUpdateParams(p *product.Product) (db.UpdateProductParams, error) {
	pid, err := uuid.Parse(p.ID().String())
	if err != nil {
		return db.UpdateProductParams{}, fmt.Errorf("product repo: parse id: %w", err)
	}
	return db.UpdateProductParams{
		ID:           pgconv.PgUUID(pid),
		Name:         p.Name(),
		GstRateBps:   gstRateColumn(p),
		DosageForm:   pgconv.ZeroToNil(p.DosageForm()),
		PackSize:     pgconv.ZeroToNil(p.PackSize()),
		HsnCode:      pgconv.ZeroToNil(p.HSNCode()),
		Manufacturer: p.Manufacturer(),
		IsActive:     p.IsActive(),
		UpdatedAt:    pgconv.PgRequiredTimestamp(p.UpdatedAt()),
		//nolint:gosec // bounded by aggregate invariant (>= 0)
		ReorderLevel: int32(p.ReorderLevel()),
		//nolint:gosec // bounded by aggregate invariant (>= 0)
		ExpiryAlertThresholdDays: int32(p.ExpiryAlertThresholdDays()),
		ProductCategory:          p.ProductCategory(),
		GstRateID:                optionalUUID(p.GSTRateID()),
		DefaultSaleRatePaise:     p.DefaultSaleRatePaise(),
		GenericName:              p.GenericName(),
		Composition:              p.Composition(),
		StorageCondition:         p.StorageCondition(),
		DrugScheduleClassID:      optionalUUID(p.DrugScheduleClassID()),
		PendingMakerKey:          pgconv.ZeroToNil(p.PendingMakerKey()),
		OwnBrand:                 p.OwnBrand(),
	}, nil
}

func rowToProduct(row db.InventoryProduct) (*product.Product, error) {
	pid := product.ID(pgconv.UUIDFromPg(row.ID).String())
	tid := tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String())
	return product.UnmarshalFromDB(product.Snapshot{
		ID:                       pid,
		TenantID:                 tid,
		SKU:                      row.Sku,
		Name:                     row.Name,
		DosageForm:               derefText(row.DosageForm),
		PackSize:                 derefText(row.PackSize),
		HSNCode:                  derefText(row.HsnCode),
		GSTRateBps:               intOrNil(row.GstRateBps),
		OwnBrand:                 row.OwnBrand,
		CreatedBy:                memberid.ID(uuidString(row.CreatedByMembershipID)),
		OperatorPersonID:         pgconv.UUIDFromPg(row.OperatorPersonID),
		Manufacturer:             row.Manufacturer,
		IsActive:                 row.IsActive,
		ReorderLevel:             int(row.ReorderLevel),
		ExpiryAlertThresholdDays: int(row.ExpiryAlertThresholdDays),
		ProductCategory:          row.ProductCategory,
		GSTRateID:                uuidString(row.GstRateID),
		DefaultSaleRatePaise:     row.DefaultSaleRatePaise,
		GenericName:              row.GenericName,
		Composition:              row.Composition,
		StorageCondition:         row.StorageCondition,
		DrugScheduleClassID:      uuidString(row.DrugScheduleClassID),
		Origin:                   originFromColumns(row.ImportID, row.SourceKey),
		PendingMakerKey:          derefText(row.PendingMakerKey),
		CreatedAt:                pgconv.TimeFromPg(row.CreatedAt),
		UpdatedAt:                pgconv.TimeFromPg(row.UpdatedAt),
	}), nil
}

// drainProductEvents maps and writes the product's pending domain events
// to the outbox within the current transaction.
func drainProductEvents(ctx context.Context, tx pgx.Tx, p *product.Product) error {
	evs := p.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	tid, err := uuid.Parse(p.TenantID().String())
	if err != nil {
		return err
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	mapped, err := mapDomainEvents(asAny)
	if err != nil {
		return fmt.Errorf("product repo: map events: %w", err)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
}

// constraintProductSourceKey is the unique index on (tenant_id, source_key) of the imported products.
const constraintProductSourceKey = "uq_products_source_key"

// isSourceKeyViolation reports whether err is a unique violation of the source key index.
func isSourceKeyViolation(err error) bool {
	return isUniqueViolationOn(err, constraintProductSourceKey)
}

// constraintProductTenantSku is the unique index on
// (tenant_id, sku) over every product, inactive ones included (migration 20261125000005).
const constraintProductTenantSku = "uq_products_tenant_sku"

// isSKUUniqueViolation reports whether err is a unique-constraint
// violation on the SKU partial unique index.
func isSKUUniqueViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return false
	}
	if pgErr.Code != pg.SQLStateUniqueViolation {
		return false
	}
	return pgErr.ConstraintName == constraintProductTenantSku
}

// optionalUUID is the column value of an optional uuid: NULL for the empty string.
func optionalUUID(s string) pgtype.UUID {
	if s == "" {
		return pgtype.UUID{}
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{} // the aggregate validated it; unreachable
	}
	return pgconv.PgUUID(id)
}

// uuidString is the string form of an optional uuid column ("" when NULL).
func uuidString(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return pgconv.UUIDFromPg(u).String()
}

// gstRateColumn is the product's gst_rate_bps column: NULL when it has no rate (an import).
func gstRateColumn(p *product.Product) *int32 {
	bps, ok := p.GSTRateBps()
	if !ok {
		return nil
	}
	v := int32(bps) //nolint:gosec // a GST slab (aggregate invariant)
	return &v
}

// intOrNil is the domain value of an optional int column.
func intOrNil(p *int32) *int {
	if p == nil {
		return nil
	}
	v := int(*p)
	return &v
}

// derefText is the domain value of an optional text column: "" when NULL.
func derefText(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// AddMany satisfies [product.Repository]: the products of one import chunk in ONE multi-row
// statement (INSERT ... SELECT FROM unnest; never COPY, which row-level security refuses), in
// the ambient unit of work or a tenant-scoped transaction of its own. An imported product has no
// events and no alert level; a product that has events is refused (this path would lose them).
// A SKU the tenant already has is [product.ErrSKUTaken] and the statement writes nothing.
func (r *ProductRepository) AddMany(ctx context.Context, tenantID tenancy.ID, ps []*product.Product) error {
	if len(ps) == 0 {
		return nil
	}
	rows, events, err := insertProductsParams(tenantID, ps)
	if err != nil {
		return err
	}
	tid := rows.TenantID
	run := func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).InsertProducts(ctx, rows); err != nil {
			switch {
			case isSourceKeyViolation(err):
				return product.ErrSourceKeyTaken
			case isSKUUniqueViolation(err):
				return product.ErrSKUTaken
			}
			return fmt.Errorf("product repo: insert many: %w", err)
		}
		if err := writeFirstStockFacts(ctx, r.q.WithTx(tx), tid, rows.Ids); err != nil {
			return err
		}
		mapped, err := mapDomainEvents(events)
		if err != nil {
			return fmt.Errorf("product repo: map events: %w", err)
		}
		return writeOutboxEvents(ctx, tx, uuid.UUID(tid.Bytes), mapped)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

// writeFirstStockFacts writes the new medicines' stock facts, zeroes, in the transaction that inserts them, so that
// none is ever missing from the orders that walk the facts. Stock movements keep them up to date through the outbox.
func writeFirstStockFacts(ctx context.Context, q *db.Queries, tenantID pgtype.UUID, ids []pgtype.UUID) error {
	if err := q.RecomputeProductStockFacts(ctx, db.RecomputeProductStockFactsParams{TenantID: tenantID, ProductIds: ids}); err != nil {
		return fmt.Errorf("product repo: stock facts: %w", err)
	}
	return nil
}

// insertProductsParams is the column arrays of [ProductRepository.AddMany], one element per
// product; a missing value is the array's neutral element (” for the texts, -1 for the rate,
// ” for own_brand), stored NULL by the statement.
//
// It also answers the products' Registered events: the chunk's one integration event is written
// with the rows, in the same transaction.
func insertProductsParams(tenantID tenancy.ID, ps []*product.Product) (db.InsertProductsParams, []any, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return db.InsertProductsParams{}, nil, fmt.Errorf("product repo: %w", err)
	}
	n := len(ps)
	rows := db.InsertProductsParams{
		TenantID: tid, Ids: make([]pgtype.UUID, 0, n), Skus: make([]string, 0, n), Names: make([]string, 0, n),
		DosageForms: make([]string, 0, n), PackSizes: make([]string, 0, n), HsnCodes: make([]string, 0, n),
		GstRateBps: make([]int32, 0, n), GstRateIds: make([]pgtype.UUID, 0, n), Manufacturers: make([]string, 0, n),
		IsActive: make([]bool, 0, n), OwnBrands: make([]string, 0, n), ProductCategories: make([]string, 0, n),
		ExpiryAlertThresholdDays: make([]int32, 0, n), DefaultSaleRatePaise: make([]int64, 0, n),
		Compositions: make([]string, 0, n), DrugScheduleClassIds: make([]pgtype.UUID, 0, n),
		CreatedByMembershipIds: make([]pgtype.UUID, 0, n), OperatorPersonIds: make([]pgtype.UUID, 0, n),
		ImportIds: make([]pgtype.UUID, 0, n), SourceKeys: make([]string, 0, n), PendingMakerKeys: make([]string, 0, n), CreatedAts: make([]pgtype.Timestamptz, 0, n),
	}
	var events []any
	for _, p := range ps {
		if p.TenantID() != tenantID {
			return db.InsertProductsParams{}, nil, fmt.Errorf("product repo: insert many: a product of %s in the batch of %s", p.TenantID(), tenantID)
		}
		for _, e := range p.PullEvents() {
			if _, ok := e.(product.Registered); !ok {
				return db.InsertProductsParams{}, nil, fmt.Errorf("product repo: insert many: product %s has an event this path would lose: %T", p.ID(), e)
			}
			events = append(events, e)
		}
		id, err := pgconv.ParseUUID("product id", p.ID().String())
		if err != nil {
			return db.InsertProductsParams{}, nil, fmt.Errorf("product repo: %w", err)
		}
		rate := int32(-1)
		if v := gstRateColumn(p); v != nil {
			rate = *v
		}
		ownBrand := ""
		if b := p.OwnBrand(); b != nil {
			ownBrand = strconv.FormatBool(*b)
		}
		rows.Ids = append(rows.Ids, id)
		rows.Skus = append(rows.Skus, p.SKU())
		rows.Names = append(rows.Names, p.Name())
		rows.DosageForms = append(rows.DosageForms, p.DosageForm())
		rows.PackSizes = append(rows.PackSizes, p.PackSize())
		rows.HsnCodes = append(rows.HsnCodes, p.HSNCode())
		rows.GstRateBps = append(rows.GstRateBps, rate)
		rows.GstRateIds = append(rows.GstRateIds, optionalUUID(p.GSTRateID()))
		rows.Manufacturers = append(rows.Manufacturers, p.Manufacturer())
		rows.IsActive = append(rows.IsActive, p.IsActive())
		rows.OwnBrands = append(rows.OwnBrands, ownBrand)
		rows.ProductCategories = append(rows.ProductCategories, p.ProductCategory())
		rows.ExpiryAlertThresholdDays = append(rows.ExpiryAlertThresholdDays, int32(p.ExpiryAlertThresholdDays())) //nolint:gosec // bounded by the aggregate
		rows.DefaultSaleRatePaise = append(rows.DefaultSaleRatePaise, p.DefaultSaleRatePaise())
		rows.Compositions = append(rows.Compositions, p.Composition())
		rows.DrugScheduleClassIds = append(rows.DrugScheduleClassIds, optionalUUID(p.DrugScheduleClassID()))
		rows.CreatedByMembershipIds = append(rows.CreatedByMembershipIds, optionalUUID(p.CreatedBy().String()))
		rows.OperatorPersonIds = append(rows.OperatorPersonIds, pgconv.PgUUIDOrNull(p.OperatorPersonID()))
		importID, sourceKey := originColumns(p.Origin())
		rows.ImportIds = append(rows.ImportIds, importID)
		key := ""
		if sourceKey != nil {
			key = *sourceKey
		}
		rows.SourceKeys = append(rows.SourceKeys, key)
		rows.PendingMakerKeys = append(rows.PendingMakerKeys, p.PendingMakerKey())
		rows.CreatedAts = append(rows.CreatedAts, pgconv.PgRequiredTimestamp(p.CreatedAt()))
	}
	return rows, events, nil
}

// ListIDsBySourceKeys satisfies [product.Repository]: the tenant's products landed from one of keys,
// keyed by source key, in the ambient unit of work or a tenant-scoped read of its own.
func (r *ProductRepository) ListIDsBySourceKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string]product.Keyed, error) {
	out := make(map[string]product.Keyed, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("product repo: %w", err)
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListProductIDsBySourceKeys(ctx, db.ListProductIDsBySourceKeysParams{TenantID: tid, SourceKeys: keys})
		if qerr != nil {
			return fmt.Errorf("product repo: list ids by source key: %w", qerr)
		}
		for _, row := range rows {
			if row.SourceKey != nil {
				out[*row.SourceKey] = product.Keyed{ID: product.ID(pgconv.UUIDFromPg(row.ID).String()), ImportID: pgconv.UUIDFromPg(row.ImportID)}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListIDsBySKU satisfies [product.Repository]: the tenant's products (active or inactive) holding
// one of skus, keyed by their SKU, in the ambient unit of work or a tenant-scoped read of its own.
func (r *ProductRepository) ListIDsBySKU(ctx context.Context, tenantID tenancy.ID, skus []string) (map[string]product.ID, error) {
	out := make(map[string]product.ID, len(skus))
	if len(skus) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("product repo: %w", err)
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListProductIDsBySKUs(ctx, db.ListProductIDsBySKUsParams{TenantID: tid, Skus: skus})
		if qerr != nil {
			return fmt.Errorf("product repo: list ids by sku: %w", qerr)
		}
		for _, row := range rows {
			out[row.Sku] = product.ID(pgconv.UUIDFromPg(row.ID).String())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListIDsByPendingMakerKeys satisfies [product.Repository]: the tenant's products waiting on one of keys
// as their maker, grouped by key (oldest first), in the ambient unit of work or a tenant-scoped read of
// its own.
func (r *ProductRepository) ListIDsByPendingMakerKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string][]product.ID, error) {
	out := make(map[string][]product.ID, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("product repo: %w", err)
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListProductIDsByPendingMakerKeys(ctx, db.ListProductIDsByPendingMakerKeysParams{TenantID: tid, Keys: keys})
		if qerr != nil {
			return fmt.Errorf("product repo: list ids by pending maker key: %w", qerr)
		}
		for _, row := range rows {
			if row.PendingMakerKey != nil {
				out[*row.PendingMakerKey] = append(out[*row.PendingMakerKey], product.ID(pgconv.UUIDFromPg(row.ID).String()))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
