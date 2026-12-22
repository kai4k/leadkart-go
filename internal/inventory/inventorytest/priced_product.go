package inventorytest

import (
	"context"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
)

// SeedPricedProduct inserts a Paracetamol product at the given list rate and one sellable batch (1000 on hand,
// expiring in about a year) printing mrp, through the shipped InsertProduct and InsertBatch inside the caller's
// tenant-scoped transaction. It returns the product id.
func SeedPricedProduct(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, mrp, listRate int64) (string, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return "", err
	}
	id, batch := uuid.New(), uuid.New()
	now := time.Now().UTC()
	author := pgconv.PgUUID(uuid.New())
	form, pack, hsn, bps := "Tablet", "10", "30049099", int32(1800)
	batchNumber, maker, licence, purchase := "LOT-"+batch.String()[:8], "Acme", "ML-1", int64(5000)
	q := db.New(tx)
	if err := q.InsertProduct(ctx, db.InsertProductParams{
		ID: pgconv.PgUUID(id), TenantID: tid, Sku: "SKU-" + id.String()[:8], Name: "Paracetamol 500mg",
		DosageForm: &form, PackSize: &pack, HsnCode: &hsn, GstRateBps: &bps, IsActive: true,
		CreatedAt: pgconv.PgRequiredTimestamp(now), UpdatedAt: pgconv.PgRequiredTimestamp(now),
		ExpiryAlertThresholdDays: 90, ProductCategory: "General", DefaultSaleRatePaise: listRate, CreatedByMembershipID: author,
	}); err != nil {
		return "", fmt.Errorf("insert product: %w", err)
	}
	if err := q.InsertBatch(ctx, db.InsertBatchParams{
		ID: pgconv.PgUUID(batch), ProductID: pgconv.PgUUID(id), TenantID: tid, BatchNumber: &batchNumber,
		ManufactureDate: pgconv.PgDate(now.AddDate(0, 0, -30)), ExpiryDate: pgconv.PgDate(expiry.MonthEnd(now.Year(), now.Month()+12)),
		ManufacturerName: &maker, ManufacturingLicenceNumber: &licence, MrpPaise: &mrp, PurchasePricePaise: &purchase,
		QuantityOnHand: 1000, CreatedAt: pgconv.PgRequiredTimestamp(now), UpdatedAt: pgconv.PgRequiredTimestamp(now), CreatedByMembershipID: author,
	}); err != nil {
		return "", fmt.Errorf("insert batch: %w", err)
	}
	return id.String(), nil
}
