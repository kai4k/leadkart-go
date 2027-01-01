package adapters

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// Tenant-scoped via TxScopeTenant (the tenant transaction helpers below); RLS filters rows by the app.tenant_id GUC.
//
// The set-based reads and writes of the maker relink, for products and batches alike: the company's
// records waiting on a supplier key, and many of them changed in ONE transaction (a maker named by
// thousands of rows must fit one handler attempt: one lock, one pipelined write, one outbox drain).

// distinctKeys is the non-nil keys, sorted.
func distinctKeys(rows []*string) []string {
	var out []string
	for _, k := range rows {
		if k != nil {
			out = append(out, *k)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ListIDsByPendingMakerKeys satisfies [batch.Repository].
func (r *BatchRepository) ListIDsByPendingMakerKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string][]batch.ID, error) {
	out := make(map[string][]batch.ID, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("batch repo: %w", err)
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListBatchIDsByPendingMakerKeys(ctx, db.ListBatchIDsByPendingMakerKeysParams{TenantID: tid, Keys: keys})
		if qerr != nil {
			return fmt.Errorf("batch repo: list ids by pending maker key: %w", qerr)
		}
		for _, row := range rows {
			if row.PendingMakerKey != nil {
				out[*row.PendingMakerKey] = append(out[*row.PendingMakerKey], batch.ID(pgconv.UUIDFromPg(row.ID).String()))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListPendingMakerKeys satisfies [batch.Repository].
func (r *BatchRepository) ListPendingMakerKeys(ctx context.Context, tenantID tenancy.ID, ids []batch.ID) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("batch repo: %w", err)
	}
	var out []string
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListPendingMakerKeysOfBatches(ctx, db.ListPendingMakerKeysOfBatchesParams{TenantID: tid, Ids: uuidsOf(ids)})
		if qerr != nil {
			return fmt.Errorf("batch repo: pending maker keys: %w", qerr)
		}
		out = distinctKeys(rows)
		return nil
	})
	return out, err
}

// UpdateByIDs satisfies [batch.Repository].
func (r *BatchRepository) UpdateByIDs(ctx context.Context, tenantID tenancy.ID, ids []batch.ID, updateFn func(*batch.Batch) (bool, error)) error {
	if len(ids) == 0 {
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateManyOnTx(ctx, tx, ids, updateFn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateManyOnTx(ctx, tx, ids, updateFn)
	})
}

func (r *BatchRepository) updateManyOnTx(ctx context.Context, tx pgx.Tx, ids []batch.ID, updateFn func(*batch.Batch) (bool, error)) error {
	q := r.q.WithTx(tx)
	rows, err := q.ListBatchesForUpdate(ctx, uuidsOf(ids))
	if err != nil {
		return fmt.Errorf("batch repo: lock many: %w", err)
	}
	var (
		changed []*batch.Batch
		args    batchRows
	)
	for _, row := range rows {
		b, err := rowToBatch(row)
		if err != nil {
			return err
		}
		expected := b.Version()
		persist, err := updateFn(b)
		if err != nil {
			return err
		}
		if !persist {
			continue
		}
		p, err := batchUpdateParams(b, expected)
		if err != nil {
			return err
		}
		changed = append(changed, b)
		args.add(p)
	}
	if len(changed) == 0 {
		return nil
	}
	if err := q.UpdateBatchesMany(ctx, args.params()); err != nil {
		return fmt.Errorf("batch repo: update many: %w", err)
	}
	var events []any
	for _, b := range changed {
		for _, e := range b.PullEvents() {
			events = append(events, e)
		}
	}
	return drainManyEvents(ctx, tx, changed[0].TenantID(), events, "batch repo")
}

// ListIDsByPendingMakerKeys: see [product.Repository] (already in product_repository_pg.go).

// ListPendingMakerKeys satisfies [product.Repository].
func (r *ProductRepository) ListPendingMakerKeys(ctx context.Context, tenantID tenancy.ID, ids []product.ID) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("product repo: %w", err)
	}
	var out []string
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListPendingMakerKeysOfProducts(ctx, db.ListPendingMakerKeysOfProductsParams{TenantID: tid, Ids: uuidsOf(ids)})
		if qerr != nil {
			return fmt.Errorf("product repo: pending maker keys: %w", qerr)
		}
		out = distinctKeys(rows)
		return nil
	})
	return out, err
}

// UpdateByIDs satisfies [product.Repository].
func (r *ProductRepository) UpdateByIDs(ctx context.Context, tenantID tenancy.ID, ids []product.ID, updateFn func(*product.Product) (bool, error)) error {
	if len(ids) == 0 {
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateManyOnTx(ctx, tx, ids, updateFn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateManyOnTx(ctx, tx, ids, updateFn)
	})
}

func (r *ProductRepository) updateManyOnTx(ctx context.Context, tx pgx.Tx, ids []product.ID, updateFn func(*product.Product) (bool, error)) error {
	q := r.q.WithTx(tx)
	rows, err := q.ListProductsForUpdate(ctx, uuidsOf(ids))
	if err != nil {
		return fmt.Errorf("product repo: lock many: %w", err)
	}
	var (
		changed []*product.Product
		args    productRows
	)
	for _, row := range rows {
		p, err := rowToProduct(row)
		if err != nil {
			return err
		}
		persist, err := updateFn(p)
		if err != nil {
			return err
		}
		if !persist {
			continue
		}
		arg, err := productUpdateParams(p)
		if err != nil {
			return err
		}
		changed = append(changed, p)
		args.add(arg)
	}
	if len(changed) == 0 {
		return nil
	}
	if err := q.UpdateProductsMany(ctx, args.params()); err != nil {
		return fmt.Errorf("product repo: update many: %w", err)
	}
	var events []any
	for _, p := range changed {
		for _, e := range p.PullEvents() {
			events = append(events, e)
		}
	}
	return drainManyEvents(ctx, tx, changed[0].TenantID(), events, "product repo")
}

// drainManyEvents maps the domain events of one write and writes them to the outbox together, in the
// transaction of the write.
func drainManyEvents(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID, events []any, what string) error {
	if len(events) == 0 {
		return nil
	}
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return err
	}
	mapped, err := mapDomainEvents(events)
	if err != nil {
		return fmt.Errorf("%s: map events: %w", what, err)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
}

// productRows is the columns of many products as the multi-row UPDATE takes them: a missing optional value
// travels as the array's neutral element (” for texts, -1 for the rate) and is stored NULL.
type productRows struct{ a db.UpdateProductsManyParams }

func (r *productRows) add(p db.UpdateProductParams) {
	a := &r.a
	rate := int32(-1)
	if p.GstRateBps != nil {
		rate = *p.GstRateBps
	}
	a.Ids = append(a.Ids, p.ID)
	a.Names = append(a.Names, p.Name)
	a.GstRateBps = append(a.GstRateBps, rate)
	a.Manufacturers = append(a.Manufacturers, p.Manufacturer)
	a.IsActive = append(a.IsActive, p.IsActive)
	a.UpdatedAts = append(a.UpdatedAts, p.UpdatedAt)
	a.ReorderLevels = append(a.ReorderLevels, p.ReorderLevel)
	a.ExpiryAlertThresholdDays = append(a.ExpiryAlertThresholdDays, p.ExpiryAlertThresholdDays)
	a.ProductCategories = append(a.ProductCategories, p.ProductCategory)
	a.GstRateIds = append(a.GstRateIds, p.GstRateID)
	a.DefaultSaleRatePaise = append(a.DefaultSaleRatePaise, p.DefaultSaleRatePaise)
	a.GenericNames = append(a.GenericNames, p.GenericName)
	a.Compositions = append(a.Compositions, p.Composition)
	a.StorageConditions = append(a.StorageConditions, p.StorageCondition)
	a.DrugScheduleClassIds = append(a.DrugScheduleClassIds, p.DrugScheduleClassID)
	a.DosageForms = append(a.DosageForms, derefText(p.DosageForm))
	a.PackSizes = append(a.PackSizes, derefText(p.PackSize))
	a.HsnCodes = append(a.HsnCodes, derefText(p.HsnCode))
	a.PendingMakerKeys = append(a.PendingMakerKeys, derefText(p.PendingMakerKey))
}

func (r *productRows) params() db.UpdateProductsManyParams { return r.a }

// batchRows is the columns of many batches as the multi-row UPDATE takes them (-1 for a missing amount).
type batchRows struct{ a db.UpdateBatchesManyParams }

func (r *batchRows) add(p db.UpdateBatchWithVersionCheckParams) {
	a := &r.a
	amount := func(v *int64) int64 {
		if v == nil {
			return -1
		}
		return *v
	}
	a.Ids = append(a.Ids, p.ID)
	a.QuantitiesOnHand = append(a.QuantitiesOnHand, p.QuantityOnHand)
	a.Versions = append(a.Versions, p.Version)
	a.UpdatedAts = append(a.UpdatedAts, p.UpdatedAt)
	a.BatchNumbers = append(a.BatchNumbers, derefText(p.BatchNumber))
	a.ManufacturerNames = append(a.ManufacturerNames, derefText(p.ManufacturerName))
	a.ManufacturingLicenceNumbers = append(a.ManufacturingLicenceNumbers, derefText(p.ManufacturingLicenceNumber))
	a.QuantitiesReserved = append(a.QuantitiesReserved, p.QuantityReserved)
	a.QuantitiesQuarantined = append(a.QuantitiesQuarantined, p.QuantityQuarantined)
	a.PurchasePricePaise = append(a.PurchasePricePaise, amount(p.PurchasePricePaise))
	a.ExpiryDates = append(a.ExpiryDates, p.ExpiryDate)
	a.ManufactureDates = append(a.ManufactureDates, p.ManufactureDate)
	a.MrpPaise = append(a.MrpPaise, amount(p.MrpPaise))
	a.SupplierIds = append(a.SupplierIds, p.SupplierID)
	a.PendingMakerKeys = append(a.PendingMakerKeys, derefText(p.PendingMakerKey))
	a.OpeningStocksPending = append(a.OpeningStocksPending, derefText(p.OpeningStockPending))
	a.CommittedAts = append(a.CommittedAts, p.CommittedAt)
	a.BlockedAts = append(a.BlockedAts, p.BlockedAt)
	a.BlockReasons = append(a.BlockReasons, derefText(p.BlockReason))
}

func (r *batchRows) params() db.UpdateBatchesManyParams { return r.a }
