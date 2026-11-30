package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/sellability/sellabilitytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

func TestReceivePurchasedStock_CreatesTheBatchThenAddsToIt(t *testing.T) {
	t.Parallel()
	products, batches, movements := newFakeProductRepo(), newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, products, tid, actor, "RC-1")
	h := command.NewReceivePurchasedStockHandler(products, batches, movements, sellabilitytest.Resolver(fixedNow),
		func() time.Time { return fixedNow }, testNewBatchID, testNewMovementID)
	cmd := command.ReceivePurchasedStockCommand{
		TenantID: tid, ProductID: p.ID(), ActorMembershipID: actor, BatchNumber: "LOT-9",
		ManufactureDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ExpiryDate: time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC),
		ManufacturerName: "Sun Remedies", ManufacturingLicenceNumber: "ML-77", MRPPaise: 12000, LandedRatePaise: 4000,
		Quantity: 125, SourceReference: "GRN-0001",
	}

	first, err := h.Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("first receipt: %v", err)
	}
	if !first.Created || first.BatchID.IsZero() {
		t.Fatalf("the first receipt creates the batch: %+v", first)
	}
	b := batches.Batches[first.BatchID]
	if b.QuantityOnHand() != 125 || b.PurchasePricePaise() != 4000 {
		t.Fatalf("on hand %d cost %d, want 125 at the landed rate 4000", b.QuantityOnHand(), b.PurchasePricePaise())
	}

	cmd.Quantity, cmd.SourceReference = 75, "GRN-0002"
	second, err := h.Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("second receipt: %v", err)
	}
	if second.Created || second.BatchID != first.BatchID {
		t.Fatalf("the second receipt adds to the same batch: %+v", second)
	}
	if got := batches.Batches[first.BatchID].QuantityOnHand(); got != 200 {
		t.Fatalf("on hand %d, want 200", got)
	}
	// PUR-M9: the batch re-costs to the weighted average: 200 at 40.00, then 100 at 46.00 → 42.00
	cmd.Quantity, cmd.LandedRatePaise, cmd.SourceReference = 100, 4600, "GRN-0003"
	if _, err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatalf("third receipt: %v", err)
	}
	if got := batches.Batches[first.BatchID].PurchasePricePaise(); got != 4200 {
		t.Fatalf("landed rate %d, want the weighted average 4200", got)
	}
}

// PUR-I8: a new batch from a goods receipt is built by the step AddBatch uses, so its rules hold here
// too: a manufacture date after the company business day is refused, and nothing is written.
func TestReceivePurchasedStock_RefusesAManufactureDateInTheFuture(t *testing.T) {
	t.Parallel()
	products, batches, movements := newFakeProductRepo(), newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, products, tid, actor, "RC-9")
	h := command.NewReceivePurchasedStockHandler(products, batches, movements, sellabilitytest.Resolver(fixedNow),
		func() time.Time { return fixedNow }, testNewBatchID, testNewMovementID)
	_, err := h.Handle(t.Context(), command.ReceivePurchasedStockCommand{
		TenantID: tid, ProductID: p.ID(), ActorMembershipID: actor, BatchNumber: "LOT-F",
		ManufactureDate: fixedNow.AddDate(0, 1, 0), ExpiryDate: time.Date(2029, 1, 31, 0, 0, 0, 0, time.UTC),
		ManufacturerName: "Sun Remedies", ManufacturingLicenceNumber: "ML-77", MRPPaise: 12000, LandedRatePaise: 4000,
		Quantity: 10, SourceReference: "GRN-0009",
	})
	if !errors.Is(err, batch.ErrManufactureDateInFuture) {
		t.Fatalf("err %v, want batch.ErrManufactureDateInFuture", err)
	}
	if len(batches.Batches) != 0 || len(movements.Movements) != 0 {
		t.Fatalf("a refused receipt wrote %d batches, %d movements", len(batches.Batches), len(movements.Movements))
	}
}

func TestReceivePurchasedStock_RefusesAMismatchedExistingBatch(t *testing.T) {
	t.Parallel()
	products, batches, movements := newFakeProductRepo(), newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, products, tid, actor, "RC-2")
	seeded := seedBatch(t, batches, p, actor, "LOT-1") // expiry 2028-01-31, MRP 25000
	h := command.NewReceivePurchasedStockHandler(products, batches, movements, sellabilitytest.Resolver(fixedNow),
		func() time.Time { return fixedNow }, testNewBatchID, testNewMovementID)
	base := command.ReceivePurchasedStockCommand{
		TenantID: tid, ProductID: p.ID(), ActorMembershipID: actor, BatchNumber: "LOT-1",
		ManufactureDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ExpiryDate: seeded.ExpiryDate(),
		ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: seeded.MRPPaise(), Quantity: 10, SourceReference: "GRN-0003",
	}

	otherMRP := base
	otherMRP.MRPPaise = 99999
	if _, err := h.Handle(t.Context(), otherMRP); !errors.Is(err, command.ErrBatchMismatch) {
		t.Fatalf("another MRP: got %v, want ErrBatchMismatch", err)
	}
	otherExpiry := base
	otherExpiry.ExpiryDate = time.Date(2029, 1, 31, 0, 0, 0, 0, time.UTC)
	if _, err := h.Handle(t.Context(), otherExpiry); !errors.Is(err, command.ErrBatchMismatch) {
		t.Fatalf("another expiry: got %v, want ErrBatchMismatch", err)
	}
	if _, err := h.Handle(t.Context(), base); err != nil {
		t.Fatalf("a matching receipt: %v", err)
	}
}

func TestReceivePurchasedStock_Refusals(t *testing.T) {
	t.Parallel()
	products, batches, movements := newFakeProductRepo(), newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, products, tid, actor, "RC-3")
	h := command.NewReceivePurchasedStockHandler(products, batches, movements, sellabilitytest.Resolver(fixedNow),
		func() time.Time { return fixedNow }, testNewBatchID, testNewMovementID)
	expired := command.ReceivePurchasedStockCommand{
		TenantID: tid, ProductID: p.ID(), ActorMembershipID: actor, BatchNumber: "OLD",
		ManufactureDate: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), ExpiryDate: time.Date(2025, 1, 31, 0, 0, 0, 0, time.UTC),
		ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: 100, Quantity: 5, SourceReference: "GRN-0004",
	}
	if _, err := h.Handle(t.Context(), expired); !errors.Is(err, batch.ErrExpired) {
		t.Fatalf("an expired batch: got %v, want batch.ErrExpired", err)
	}
	if len(batches.Batches) != 0 {
		t.Fatalf("a refused receipt leaves no batch behind")
	}
	zero := expired
	zero.Quantity = 0
	if _, err := h.Handle(t.Context(), zero); !errors.Is(err, batch.ErrInvalid) {
		t.Fatalf("zero quantity: got %v, want batch.ErrInvalid", err)
	}
}
