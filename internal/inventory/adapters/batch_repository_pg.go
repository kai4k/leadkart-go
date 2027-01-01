package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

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
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// BatchRepository is the pgx/sqlc-backed [batch.Repository].
// Tenant-scoped via TxScopeTenant.
//
// UpdateByID uses SELECT ... FOR UPDATE before loading the aggregate
// so concurrent writers serialize at the DB layer; no application
// retry loop is needed. Pessimistic locking is correct for hot-row
// counters (Postgres §13.3.2 + Stripe ledger + DDIA Ch.7). The
// version column is kept as defense-in-depth and audit signal; the
// WHERE version=$expected predicate cannot fail because the row lock
// prevents two writers from sharing an expected version.
type BatchRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewBatchRepository constructs a BatchRepository.
func NewBatchRepository(pool *pgxpool.Pool, tx *pg.Transactor) *BatchRepository {
	return &BatchRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [batch.Repository]. Joins surrounding UoW tx; GUC
// bound from b.TenantID() (ADR 0062).
func (r *BatchRepository) Add(ctx context.Context, b *batch.Batch) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, b)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(b.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, b)
	})
}

func (r *BatchRepository) addOnTx(ctx context.Context, tx pgx.Tx, b *batch.Batch) error {
	q := r.q.WithTx(tx)
	if err := insertBatchRow(ctx, q, b); err != nil {
		return err
	}
	return drainBatchEvents(ctx, tx, b)
}

// UpdateByID satisfies [batch.Repository]. Acquires SELECT ... FOR UPDATE
// before loading the aggregate; see [BatchRepository] for rationale.
// GUC bound from tenantID (ADR 0062).
func (r *BatchRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id batch.ID, updateFn func(*batch.Batch) (bool, error)) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOnTx(ctx, tx, id, updateFn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, id, updateFn)
	})
}

// lockBatchRowForUpdate acquires SELECT ... FOR UPDATE on the batches row.
// Concurrent callers block until this tx commits or rolls back; Postgres
// releases the lock on tx end or connection drop automatically.
// Returns batch.ErrNotFound for a missing row.
func (r *BatchRepository) lockBatchRowForUpdate(ctx context.Context, tx pgx.Tx, id batch.ID) error {
	bid, err := uuid.Parse(id.String())
	if err != nil {
		return fmt.Errorf("batch repo: parse id %q: %w", id, err)
	}
	if _, scanErr := r.q.WithTx(tx).LockBatchForUpdate(ctx, pgconv.PgUUID(bid)); scanErr != nil {
		if errors.Is(scanErr, pgx.ErrNoRows) {
			return batch.ErrNotFound
		}
		return fmt.Errorf("batch repo: lock for update: %w", scanErr)
	}
	return nil
}

func (r *BatchRepository) updateOnTx(ctx context.Context, tx pgx.Tx, id batch.ID, updateFn func(*batch.Batch) (bool, error)) error {
	// Acquire row lock first; concurrent writers block until our tx
	// commits, so the version check below can never fail in production
	// (Postgres §13.3.2 lock-then-read pattern).
	if err := r.lockBatchRowForUpdate(ctx, tx, id); err != nil {
		return err
	}
	q := r.q.WithTx(tx)
	b, err := loadBatch(ctx, q, id)
	if err != nil {
		return err
	}
	expectedVersion := b.Version()
	shouldPersist, err := updateFn(b)
	if err != nil {
		return err
	}
	if !shouldPersist {
		return nil
	}
	// WHERE version=$expected is defense-in-depth; rowsAffected==0
	// signals a programmer error (e.g. external SQL bypass), not a
	// real race (the row lock prevents that).
	rowsAffected, err := persistBatchState(ctx, q, b, expectedVersion)
	if err != nil {
		return err
	}
	if rowsAffected == 0 {
		return batch.ErrConcurrencyConflict
	}
	return drainBatchEvents(ctx, tx, b)
}

// GetByID satisfies [batch.Repository]. GUC bound from tenantID (ADR 0062). Joins the
// transaction in ctx when there is one.
func (r *BatchRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id batch.ID) (*batch.Batch, error) {
	var out *batch.Batch
	err := r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		got, err := loadBatch(ctx, q, id)
		if err != nil {
			return err
		}
		out = got
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetByProductAndNumber satisfies [batch.Repository]. GUC bound from tenantID (ADR 0062). Joins the
// transaction in ctx when there is one.
func (r *BatchRepository) GetByProductAndNumber(ctx context.Context, tenantID tenancy.ID, productID product.ID, batchNumber string) (*batch.Batch, error) {
	pid, err := uuid.Parse(productID.String())
	if err != nil {
		return nil, fmt.Errorf("batch repo: parse product id: %w", err)
	}
	var out *batch.Batch
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetBatchByProductAndNumber(ctx, db.GetBatchByProductAndNumberParams{ProductID: pgconv.PgUUID(pid), BatchNumber: batchNumber})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return batch.ErrNotFound
			}
			return fmt.Errorf("batch repo: get by product and number: %w", qerr)
		}
		got, perr := rowToBatch(row)
		out = got
		return perr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListByProductPage satisfies [batch.Repository]. The page is ordered expiry_date DESC NULLS FIRST, id DESC,
// the order of idx_batches_product: the batches without an expiry first (by id), then the dated ones. One
// statement merges two bounded walks of that index (ListBatchesByProductPage), so the page is one snapshot
// and one round trip. The cursor of a batch without an expiry carries its id and no date; a dated one
// carries its expiry. GUC bound from tenantID (ADR 0062).
func (r *BatchRepository) ListByProductPage(ctx context.Context, tenantID tenancy.ID, productID product.ID, filter batch.ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*batch.Batch], error) {
	pid, err := uuid.Parse(productID.String())
	if err != nil {
		return pagination.Page[*batch.Batch]{}, fmt.Errorf("batch repo: parse product id: %w", err)
	}

	// The first page and a cursor on a batch without an expiry start in the no-expiry region (and the dated
	// walk from its top); a dated cursor ends the no-expiry walk (no id is below uuid.Nil) and bounds the dated one.
	noExpiryAfter, datedExpiry, datedID := uuid.Max, pagination.FirstPageSortValue(), uuid.Max
	if cursor.ID != "" {
		id, perr := uuid.Parse(cursor.ID)
		if perr != nil {
			return pagination.Page[*batch.Batch]{}, fmt.Errorf("batch repo: parse cursor id: %w", perr)
		}
		if cursor.SortValue.IsZero() {
			noExpiryAfter = id
		} else {
			noExpiryAfter, datedExpiry, datedID = uuid.Nil, cursor.SortValue, id
		}
	}
	// The one lower bound of the dated walk: the sellable bound, unless expired batches are included.
	minExpiry := pgconv.PgDate(filter.MinSellable)
	if filter.IncludeExpired {
		minExpiry = pgconv.PgDateBeforeAll()
	}

	var out []*batch.Batch
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListBatchesByProductPage(ctx, db.ListBatchesByProductPageParams{
			ProductID:        pgconv.PgUUID(pid),
			NoExpiryCursorID: pgconv.PgUUID(noExpiryAfter),
			MinExpiry:        minExpiry,
			CursorExpiryDate: pgconv.PgDate(datedExpiry),
			CursorID:         pgconv.PgUUID(datedID),
			//nolint:gosec // pageSize clamped to MaxPageSize (200)
			Limit: int32(pageSize + 1),
		})
		if err != nil {
			return fmt.Errorf("batch repo: list page: %w", err)
		}
		for _, row := range rows {
			b, perr := rowToBatch(row)
			if perr != nil {
				return perr
			}
			out = append(out, b)
		}
		return nil
	})
	if err != nil {
		return pagination.Page[*batch.Batch]{}, err
	}
	page, err := pagination.BuildPage(out, pageSize, pagination.BindTenant(pagination.ListInventoryProductBatches, tenantID), func(b *batch.Batch) pagination.Cursor {
		if !b.HasExpiry() {
			return pagination.Cursor{ID: b.ID().String()} // no date: the no-expiry region
		}
		return pagination.Cursor{SortValue: b.ExpiryDate(), ID: b.ID().String()}
	})
	if err != nil {
		return pagination.Page[*batch.Batch]{}, err
	}
	if page.Items == nil {
		page.Items = []*batch.Batch{}
	}
	return page, nil
}

// ListFefoForProduct satisfies [batch.Repository]. Tenant-scoped read
// — GUC bound from the explicit tenantID parameter (TDL canon per
// ADR 0062). FEFO ordering (expiry_date ASC, id ASC) per BRD §6.5;
// unsellable batches are filtered in SQL by the one bound, minSellable.
func (r *BatchRepository) ListFefoForProduct(ctx context.Context, tenantID tenancy.ID, productID product.ID, minSellable time.Time) ([]*batch.Batch, error) {
	pid, err := uuid.Parse(productID.String())
	if err != nil {
		return nil, fmt.Errorf("batch repo: parse product id: %w", err)
	}
	var out []*batch.Batch
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListFefoBatchesForProduct(ctx, db.ListFefoBatchesForProductParams{
			ProductID:   pgconv.PgUUID(pid),
			MinSellable: pgconv.PgDate(minSellable),
		})
		if err != nil {
			return fmt.Errorf("batch repo: list fefo: %w", err)
		}
		for _, row := range rows {
			b, perr := rowToBatch(row)
			if perr != nil {
				return perr
			}
			out = append(out, b)
		}
		return nil
	})
	return out, err
}

// ----- Helpers ---------------------------------------------------------------

func loadBatch(ctx context.Context, q *db.Queries, id batch.ID) (*batch.Batch, error) {
	bid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("batch repo: parse id %q: %w", id, err)
	}
	row, err := q.GetBatchByID(ctx, pgconv.PgUUID(bid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, batch.ErrNotFound
		}
		return nil, fmt.Errorf("batch repo: get by id: %w", err)
	}
	return rowToBatch(row)
}

func insertBatchRow(ctx context.Context, q *db.Queries, b *batch.Batch) error {
	bid, err := uuid.Parse(b.ID().String())
	if err != nil {
		return fmt.Errorf("batch repo: parse id: %w", err)
	}
	pid, err := uuid.Parse(b.ProductID().String())
	if err != nil {
		return fmt.Errorf("batch repo: parse product_id: %w", err)
	}
	tid, err := uuid.Parse(b.TenantID().String())
	if err != nil {
		return fmt.Errorf("batch repo: parse tenant_id: %w", err)
	}
	importID, sourceKey := originColumns(b.Origin())
	err = q.InsertBatch(ctx, db.InsertBatchParams{
		ID:                         pgconv.PgUUID(bid),
		ProductID:                  pgconv.PgUUID(pid),
		TenantID:                   pgconv.PgUUID(tid),
		BatchNumber:                pgconv.ZeroToNil(b.BatchNumber()),
		ManufactureDate:            pgconv.PgDate(b.ManufactureDate()),
		ExpiryDate:                 pgconv.PgDate(b.ExpiryDate()),
		ManufacturerName:           pgconv.ZeroToNil(b.ManufacturerName()),
		ManufacturingLicenceNumber: pgconv.ZeroToNil(b.ManufacturingLicenceNumber()),
		MrpPaise:                   pgconv.PtrIf(b.MRPPaise()),
		PurchasePricePaise:         pgconv.PtrIf(b.PurchasePricePaise()),
		QuantityOnHand:             b.QuantityOnHand(),
		Version:                    b.Version(),
		CreatedAt:                  pgconv.PgRequiredTimestamp(b.CreatedAt()),
		UpdatedAt:                  pgconv.PgRequiredTimestamp(b.UpdatedAt()),
		SupplierID:                 optionalUUID(b.SupplierID()),
		CreatedByMembershipID:      optionalUUID(b.CreatedBy().String()),
		OperatorPersonID:           pgconv.PgUUIDOrNull(b.OperatorPersonID()),
		ImportID:                   importID,
		SourceKey:                  sourceKey,
	})
	if err != nil {
		if isBatchSourceKeyViolation(err) {
			return batch.ErrSourceKeyTaken
		}
		if isBatchNumberUniqueViolation(err) {
			return batch.ErrBatchNumberTaken
		}
		if isFKViolation(err) {
			// Composite-FK (product_id, tenant_id) violation — missing or cross-tenant parent.
			return product.ErrNotFound
		}
		return fmt.Errorf("batch repo: insert: %w", err)
	}
	return nil
}

// persistBatchState writes mutable Batch state with WHERE version=$expected
// and bumps version. Returns rows-affected so the caller can detect 0 → conflict.
func persistBatchState(ctx context.Context, q *db.Queries, b *batch.Batch, expectedVersion int64) (int64, error) {
	arg, err := batchUpdateParams(b, expectedVersion)
	if err != nil {
		return 0, err
	}
	rowsAffected, err := q.UpdateBatchWithVersionCheck(ctx, arg)
	if err != nil {
		if isBatchNumberUniqueViolation(err) {
			return 0, batch.ErrBatchNumberTaken // a number filled in that another batch of the product has
		}
		return 0, fmt.Errorf("batch repo: update: %w", err)
	}
	return rowsAffected, nil
}

// batchUpdateParams is the whole state of b as the versioned UPDATE writes it.
func batchUpdateParams(b *batch.Batch, expectedVersion int64) (db.UpdateBatchWithVersionCheckParams, error) {
	bid, err := uuid.Parse(b.ID().String())
	if err != nil {
		return db.UpdateBatchWithVersionCheckParams{}, fmt.Errorf("batch repo: parse id: %w", err)
	}
	return db.UpdateBatchWithVersionCheckParams{
		ID:                         pgconv.PgUUID(bid),
		QuantityOnHand:             b.QuantityOnHand(),
		QuantityReserved:           b.QuantityReserved(),
		QuantityQuarantined:        b.QuantityQuarantined(),
		Version:                    b.Version(),
		UpdatedAt:                  pgconv.PgRequiredTimestamp(b.UpdatedAt()),
		BatchNumber:                pgconv.ZeroToNil(b.BatchNumber()),
		ManufacturerName:           pgconv.ZeroToNil(b.ManufacturerName()),
		ManufacturingLicenceNumber: pgconv.ZeroToNil(b.ManufacturingLicenceNumber()),
		PurchasePricePaise:         pgconv.PtrIf(b.PurchasePricePaise()),
		MrpPaise:                   pgconv.PtrIf(b.MRPPaise()),
		ExpiryDate:                 pgconv.PgDate(b.ExpiryDate()),
		ManufactureDate:            pgconv.PgDate(b.ManufactureDate()),
		VersionExpected:            expectedVersion,
		SupplierID:                 optionalUUID(b.SupplierID()),
		PendingMakerKey:            pgconv.ZeroToNil(b.PendingMakerKey()),
		OpeningStockPending:        pgconv.ZeroToNil(b.OpeningStockPending()),
		CommittedAt:                pgconv.PgTimestamp(b.CommittedAt()),
		BlockedAt:                  pgconv.PgTimestamp(b.BlockedAt()),
		BlockReason:                pgconv.ZeroToNil(b.BlockReason()),
	}, nil
}

func drainBatchEvents(ctx context.Context, tx pgx.Tx, b *batch.Batch) error {
	evs := b.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	tid, err := uuid.Parse(b.TenantID().String())
	if err != nil {
		return err
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	mapped, err := mapDomainEvents(asAny)
	if err != nil {
		return fmt.Errorf("batch repo: map events: %w", err)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
}

func rowToBatch(row db.InventoryBatch) (*batch.Batch, error) {
	bid := batch.ID(pgconv.UUIDFromPg(row.ID).String())
	pid := product.ID(pgconv.UUIDFromPg(row.ProductID).String())
	tid := tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String())
	return batch.UnmarshalFromDB(batch.Snapshot{
		ID:                         bid,
		ProductID:                  pid,
		TenantID:                   tid,
		BatchNumber:                derefText(row.BatchNumber),
		ManufactureDate:            pgconv.TimeFromPgDate(row.ManufactureDate),
		ExpiryDate:                 pgconv.TimeFromPgDate(row.ExpiryDate),
		ManufacturerName:           derefText(row.ManufacturerName),
		ManufacturingLicenceNumber: derefText(row.ManufacturingLicenceNumber),
		MRPPaise:                   row.MrpPaise,
		PurchasePricePaise:         row.PurchasePricePaise,
		SupplierID:                 uuidString(row.SupplierID),
		CreatedBy:                  memberid.ID(uuidString(row.CreatedByMembershipID)),
		OperatorPersonID:           pgconv.UUIDFromPg(row.OperatorPersonID),
		Origin:                     originFromColumns(row.ImportID, row.SourceKey),
		PendingMakerKey:            derefText(row.PendingMakerKey),
		OpeningStockPending:        derefText(row.OpeningStockPending),
		CommittedAt:                pgconv.TimeFromPg(row.CommittedAt),
		BlockedAt:                  pgconv.TimeFromPg(row.BlockedAt),
		BlockReason:                derefText(row.BlockReason),
		QuantityOnHand:             row.QuantityOnHand,
		QuantityReserved:           row.QuantityReserved,
		QuantityQuarantined:        row.QuantityQuarantined,
		Version:                    row.Version,
		CreatedAt:                  pgconv.TimeFromPg(row.CreatedAt),
		UpdatedAt:                  pgconv.TimeFromPg(row.UpdatedAt),
	}), nil
}

const constraintBatchNumber = "uq_batches_product_number"

// constraintBatchSourceKey is the unique index on (tenant_id, source_key) of the imported batches.
const constraintBatchSourceKey = "uq_batches_source_key"

// isBatchSourceKeyViolation reports whether err is a unique violation of the source key index.
func isBatchSourceKeyViolation(err error) bool {
	return isUniqueViolationOn(err, constraintBatchSourceKey)
}

// isBatchNumberUniqueViolation reports whether err is a unique-constraint
// violation on the (product_id, batch_number) partial index.
func isBatchNumberUniqueViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return false
	}
	if pgErr.Code != pg.SQLStateUniqueViolation {
		return false
	}
	return pgErr.ConstraintName == constraintBatchNumber
}

// isFKViolation reports whether err is SQLSTATE 23503 (foreign key
// violation), used to surface batches.fk_batches_product_same_tenant
// breaches as product.ErrNotFound.
func isFKViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return false
	}
	return pgErr.Code == pg.SQLStateForeignKeyViolation
}

// ListIncompleteForProduct satisfies [batch.Repository]: the product's batches FEFO leaves out
// only for a gap (no expiry, or no MRP). GUC bound from tenantID (ADR 0062); joins the
// transaction in ctx.
func (r *BatchRepository) ListIncompleteForProduct(ctx context.Context, tenantID tenancy.ID, productID product.ID, minSellable time.Time) ([]*batch.Batch, error) {
	pid, err := pgconv.ParseUUID("product id", productID.String())
	if err != nil {
		return nil, fmt.Errorf("batch repo: %w", err)
	}
	var out []*batch.Batch
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListIncompleteBatchesForProduct(ctx, db.ListIncompleteBatchesForProductParams{ProductID: pid, MinSellable: pgconv.PgDate(minSellable)})
		if qerr != nil {
			return fmt.Errorf("batch repo: list incomplete: %w", qerr)
		}
		for _, row := range rows {
			b, perr := rowToBatch(row)
			if perr != nil {
				return perr
			}
			out = append(out, b)
		}
		return nil
	})
	return out, err
}

// AddMany satisfies [batch.Repository]: the batches of one import chunk in ONE multi-row
// statement (INSERT ... SELECT FROM unnest; never COPY, which row-level security refuses), in
// the ambient unit of work or a tenant-scoped transaction of its own. An imported batch has no
// events (a batch that has some is refused: this path would lose them) and holds only its opening
// stock, which the caller posts as one inbound movement in the same transaction
// (stockmovement.Repository.AddMany).
func (r *BatchRepository) AddMany(ctx context.Context, tenantID tenancy.ID, bs []*batch.Batch) error {
	if len(bs) == 0 {
		return nil
	}
	rows, events, err := insertBatchesParams(tenantID, bs)
	if err != nil {
		return err
	}
	tid := rows.TenantID
	run := func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).InsertBatches(ctx, rows); err != nil {
			switch {
			case isBatchSourceKeyViolation(err):
				return batch.ErrSourceKeyTaken
			case isBatchNumberUniqueViolation(err):
				return batch.ErrBatchNumberTaken
			case isFKViolation(err):
				return product.ErrNotFound
			}
			return fmt.Errorf("batch repo: insert many: %w", err)
		}
		mapped, err := mapDomainEvents(events)
		if err != nil {
			return fmt.Errorf("batch repo: map events: %w", err)
		}
		return writeOutboxEvents(ctx, tx, uuid.UUID(tid.Bytes), mapped)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

// insertBatchesParams is the column arrays of [BatchRepository.AddMany], one element per batch;
// a missing value is the array's neutral element (” for the texts, -1 for the amounts, NULL for
// the dates and the supplier), stored NULL by the statement.
//
// It also answers the batches' Registered events (each stamped with its opening stock): the chunk's
// one integration event is written with the rows, in the same transaction.
func insertBatchesParams(tenantID tenancy.ID, bs []*batch.Batch) (db.InsertBatchesParams, []any, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return db.InsertBatchesParams{}, nil, fmt.Errorf("batch repo: %w", err)
	}
	n := len(bs)
	rows := db.InsertBatchesParams{
		TenantID: tid, Ids: make([]pgtype.UUID, 0, n), ProductIds: make([]pgtype.UUID, 0, n), BatchNumbers: make([]string, 0, n),
		ManufactureDates: make([]pgtype.Date, 0, n), ExpiryDates: make([]pgtype.Date, 0, n),
		ManufacturerNames: make([]string, 0, n), ManufacturingLicenceNumbers: make([]string, 0, n),
		MrpPaise: make([]int64, 0, n), PurchasePricePaise: make([]int64, 0, n), SupplierIds: make([]pgtype.UUID, 0, n),
		CreatedByMembershipIds: make([]pgtype.UUID, 0, n), OperatorPersonIds: make([]pgtype.UUID, 0, n),
		QuantitiesOnHand: make([]int64, 0, n), Versions: make([]int64, 0, n),
		ImportIds: make([]pgtype.UUID, 0, n), SourceKeys: make([]string, 0, n), PendingMakerKeys: make([]string, 0, n), OpeningStocksPending: make([]string, 0, n), CreatedAts: make([]pgtype.Timestamptz, 0, n),
	}
	var events []any
	amount := func(v int64, ok bool) int64 {
		if !ok {
			return -1
		}
		return v
	}
	for _, b := range bs {
		if b.TenantID() != tenantID {
			return db.InsertBatchesParams{}, nil, fmt.Errorf("batch repo: insert many: a batch of %s in the batch of %s", b.TenantID(), tenantID)
		}
		for _, e := range b.PullEvents() {
			if _, ok := e.(batch.Registered); !ok {
				return db.InsertBatchesParams{}, nil, fmt.Errorf("batch repo: insert many: batch %s has an event this path would lose: %T", b.ID(), e)
			}
			events = append(events, e)
		}
		if b.QuantityReserved() != 0 || b.QuantityQuarantined() != 0 {
			return db.InsertBatchesParams{}, nil, fmt.Errorf("batch repo: insert many: batch %s holds stock apart (only its opening stock goes in with it)", b.ID())
		}
		id, err := pgconv.ParseUUID("batch id", b.ID().String())
		if err != nil {
			return db.InsertBatchesParams{}, nil, fmt.Errorf("batch repo: %w", err)
		}
		pid, err := pgconv.ParseUUID("product id", b.ProductID().String())
		if err != nil {
			return db.InsertBatchesParams{}, nil, fmt.Errorf("batch repo: %w", err)
		}
		rows.Ids = append(rows.Ids, id)
		rows.ProductIds = append(rows.ProductIds, pid)
		rows.BatchNumbers = append(rows.BatchNumbers, b.BatchNumber())
		rows.ManufactureDates = append(rows.ManufactureDates, pgconv.PgDate(b.ManufactureDate()))
		rows.ExpiryDates = append(rows.ExpiryDates, pgconv.PgDate(b.ExpiryDate()))
		rows.ManufacturerNames = append(rows.ManufacturerNames, b.ManufacturerName())
		rows.ManufacturingLicenceNumbers = append(rows.ManufacturingLicenceNumbers, b.ManufacturingLicenceNumber())
		rows.MrpPaise = append(rows.MrpPaise, amount(b.MRPPaise()))
		rows.PurchasePricePaise = append(rows.PurchasePricePaise, amount(b.PurchasePricePaise()))
		rows.SupplierIds = append(rows.SupplierIds, optionalUUID(b.SupplierID()))
		rows.CreatedByMembershipIds = append(rows.CreatedByMembershipIds, optionalUUID(b.CreatedBy().String()))
		rows.OperatorPersonIds = append(rows.OperatorPersonIds, pgconv.PgUUIDOrNull(b.OperatorPersonID()))
		rows.QuantitiesOnHand = append(rows.QuantitiesOnHand, b.QuantityOnHand())
		rows.Versions = append(rows.Versions, b.Version())
		importID, sourceKey := originColumns(b.Origin())
		rows.ImportIds = append(rows.ImportIds, importID)
		key := ""
		if sourceKey != nil {
			key = *sourceKey
		}
		rows.SourceKeys = append(rows.SourceKeys, key)
		rows.PendingMakerKeys = append(rows.PendingMakerKeys, b.PendingMakerKey())
		rows.OpeningStocksPending = append(rows.OpeningStocksPending, b.OpeningStockPending())
		rows.CreatedAts = append(rows.CreatedAts, pgconv.PgRequiredTimestamp(b.CreatedAt()))
	}
	return rows, events, nil
}

// ListIDsBySourceKeys satisfies [batch.Repository]: the tenant's batches landed from one of keys,
// keyed by source key, in the ambient unit of work or a tenant-scoped read of its own.
func (r *BatchRepository) ListIDsBySourceKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string]batch.Keyed, error) {
	out := make(map[string]batch.Keyed, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("batch repo: %w", err)
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListBatchIDsBySourceKeys(ctx, db.ListBatchIDsBySourceKeysParams{TenantID: tid, SourceKeys: keys})
		if qerr != nil {
			return fmt.Errorf("batch repo: list ids by source key: %w", qerr)
		}
		for _, row := range rows {
			if row.SourceKey != nil {
				out[*row.SourceKey] = batch.Keyed{ID: batch.ID(pgconv.UUIDFromPg(row.ID).String()), ImportID: pgconv.UUIDFromPg(row.ImportID)}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListIDsByNumber satisfies [batch.Repository]: the tenant's batches holding one of keys, in the
// ambient unit of work or a tenant-scoped read of its own.
func (r *BatchRepository) ListIDsByNumber(ctx context.Context, tenantID tenancy.ID, keys []batch.NumberKey) (map[batch.NumberKey]batch.ID, error) {
	out := make(map[batch.NumberKey]batch.ID, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("batch repo: %w", err)
	}
	params := db.ListBatchIDsByNumbersParams{TenantID: tid, ProductIds: make([]pgtype.UUID, 0, len(keys)), BatchNumbers: make([]string, 0, len(keys))}
	for _, k := range keys {
		pid, err := pgconv.ParseUUID("product id", k.ProductID.String())
		if err != nil {
			return nil, fmt.Errorf("batch repo: %w", err)
		}
		params.ProductIds = append(params.ProductIds, pid)
		params.BatchNumbers = append(params.BatchNumbers, k.BatchNumber)
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListBatchIDsByNumbers(ctx, params)
		if qerr != nil {
			return fmt.Errorf("batch repo: list ids by number: %w", qerr)
		}
		for _, row := range rows {
			k := batch.NumberKey{ProductID: product.ID(pgconv.UUIDFromPg(row.ProductID).String()), BatchNumber: derefText(row.BatchNumber)}
			out[k] = batch.ID(pgconv.UUIDFromPg(row.ID).String())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
