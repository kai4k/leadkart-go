// Package inventorytest holds Inventory probes and forced states for tests in other packages.
//
// It exists so that a test never writes SQL: every function goes through a shipped
// [db.Queries] method, inside the tenant-scoped transaction the caller already holds
// ([pg.Transactor.WithinTxPgxTenant]). The raw-SQL gate counts sites in this package like
// any other (internal/architecture/test_parity_arch_test.go).
package inventorytest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
)

// BatchStock is a batch's on-hand units, reserved units and row version.
func BatchStock(ctx context.Context, tx pgx.Tx, batchID string) (onHand, reserved, version int64, err error) {
	id, err := pgconv.ParseUUID("batch id", batchID)
	if err != nil {
		return 0, 0, 0, err
	}
	b, err := db.New(tx).GetBatchByID(ctx, id)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("read batch %s: %w", batchID, err)
	}
	return b.QuantityOnHand, b.QuantityReserved, b.Version, nil
}

// SetBatchExpiry forces a batch's printed expiry, the way a clock moving past it would: the
// shipped read-modify-write (GetBatchByID, UpdateBatchWithVersionCheck) with the row's own
// version carried across unchanged, so nothing but the expiry differs.
func SetBatchExpiry(ctx context.Context, tx pgx.Tx, batchID string, expiry time.Time) error {
	id, err := pgconv.ParseUUID("batch id", batchID)
	if err != nil {
		return err
	}
	q := db.New(tx)
	b, err := q.GetBatchByID(ctx, id)
	if err != nil {
		return fmt.Errorf("read batch %s: %w", batchID, err)
	}
	n, err := q.UpdateBatchWithVersionCheck(ctx, db.UpdateBatchWithVersionCheckParams{
		ID:                         b.ID,
		QuantityOnHand:             b.QuantityOnHand,
		Version:                    b.Version,
		UpdatedAt:                  b.UpdatedAt,
		ManufacturerName:           b.ManufacturerName,
		ManufacturingLicenceNumber: b.ManufacturingLicenceNumber,
		BatchNumber:                b.BatchNumber,
		QuantityReserved:           b.QuantityReserved,
		QuantityQuarantined:        b.QuantityQuarantined,
		PurchasePricePaise:         b.PurchasePricePaise,
		ExpiryDate:                 pgconv.PgDate(expiry),
		ManufactureDate:            b.ManufactureDate,
		MrpPaise:                   b.MrpPaise,
		SupplierID:                 b.SupplierID,
		PendingMakerKey:            b.PendingMakerKey,
		OpeningStockPending:        b.OpeningStockPending,
		CommittedAt:                b.CommittedAt,
		VersionExpected:            b.Version,
	})
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("the batch was not updated")
	}
	return nil
}

// Movement is one ledger row.
type Movement = db.ListMovementsByProductPageRow

// MovementsBySource is every ledger row a source (an order id) wrote, oldest first. The ledger is read
// by product (ListProductsByTenantPage, ListMovementsByProductPage), as no shipped query reads it by source.
func MovementsBySource(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, source string) ([]Movement, error) {
	tid, err := pgconv.ParseUUID("tenant id", string(tenantID))
	if err != nil {
		return nil, err
	}
	q := db.New(tx)
	products, err := q.ListProductsByTenantPage(ctx, db.ListProductsByTenantPageParams{
		TenantID: tid, CursorCreatedAt: farFuture(), CursorID: maxUUID(), Limit: 100000,
	})
	if err != nil {
		return nil, err
	}
	var out []Movement
	for _, p := range products {
		rows, err := q.ListMovementsByProductPage(ctx, db.ListMovementsByProductPageParams{
			TenantID: tid, ProductID: p.ID, CursorOccurredAt: farFuture(), CursorID: maxUUID(), RowLimit: 100000,
		})
		if err != nil {
			return nil, err
		}
		for _, m := range rows {
			if m.SourceReference != nil && *m.SourceReference == source {
				out = append(out, m)
			}
		}
	}
	slices.SortFunc(out, func(a, b Movement) int {
		if c := a.OccurredAt.Time.Compare(b.OccurredAt.Time); c != 0 {
			return c
		}
		return bytes.Compare(a.ID.Bytes[:], b.ID.Bytes[:])
	})
	return out, nil
}

func farFuture() pgtype.Timestamptz { return pgconv.PgRequiredTimestamp(time.Now().AddDate(100, 0, 0)) }

func maxUUID() pgtype.UUID {
	return pgtype.UUID{Bytes: [16]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, Valid: true}
}

// TamperMovement appends one ledger row shaped like the source's first reservation, with the type
// and quantity given: a ledger no command could have written.
func TamperMovement(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, source, typ string, qty int64) error {
	rows, err := MovementsBySource(ctx, tx, tenantID, source)
	if err != nil {
		return err
	}
	for _, m := range rows {
		if m.Type != "reservation" {
			continue
		}
		return db.New(tx).InsertStockMovement(ctx, db.InsertStockMovementParams{
			ID:                  pgconv.PgUUID(ids.NewV7()),
			BatchID:             m.BatchID,
			ProductID:           m.ProductID,
			TenantID:            m.TenantID,
			Type:                typ,
			Quantity:            qty,
			QuantityOnHandAfter: m.QuantityOnHandAfter,
			Reason:              "test: tampered ledger",
			ActorMembershipID:   m.ActorMembershipID,
			SourceReference:     m.SourceReference,
			OccurredAt:          pgconv.PgRequiredTimestamp(time.Now()),
		})
	}
	return fmt.Errorf("source %s has no reservation to copy", source)
}

// StockRequestExists reports whether Inventory decided the request.
func StockRequestExists(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, requestID string) (bool, error) {
	id, err := pgconv.ParseUUID("request id", requestID)
	if err != nil {
		return false, err
	}
	tid, err := pgconv.ParseUUID("tenant id", string(tenantID))
	if err != nil {
		return false, err
	}
	_, err = db.New(tx).GetStockRequest(ctx, db.GetStockRequestParams{ID: id, TenantID: tid})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// CountBatchesOfProduct is how many batches a product has.
func CountBatchesOfProduct(ctx context.Context, tx pgx.Tx, productID string) (int, error) {
	id, err := pgconv.ParseUUID("product id", productID)
	if err != nil {
		return 0, err
	}
	rows, err := db.New(tx).ListBatchesByProductPage(ctx, db.ListBatchesByProductPageParams{
		Limit: 100000, ProductID: id, NoExpiryCursorID: maxUUID(),
		MinExpiry: pgconv.PgDate(time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)), CursorExpiryDate: pgconv.PgDate(time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)), CursorID: maxUUID(),
	})
	return len(rows), err
}

// CountMovementsOfProduct is how many ledger rows a product has.
func CountMovementsOfProduct(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, productID string) (int, error) {
	tid, err := pgconv.ParseUUID("tenant id", string(tenantID))
	if err != nil {
		return 0, err
	}
	id, err := pgconv.ParseUUID("product id", productID)
	if err != nil {
		return 0, err
	}
	rows, err := db.New(tx).ListMovementsByProductPage(ctx, db.ListMovementsByProductPageParams{
		TenantID: tid, ProductID: id, CursorOccurredAt: farFuture(), CursorID: maxUUID(), RowLimit: 100000,
	})
	return len(rows), err
}
