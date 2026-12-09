package command_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/sellability/sellabilitytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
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
	if b.QuantityOnHand() != 125 || costOf(b) != 4000 {
		t.Fatalf("on hand %d cost %d, want 125 at the landed rate 4000", b.QuantityOnHand(), costOf(b))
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
	if got := costOf(batches.Batches[first.BatchID]); got != 4200 {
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
		ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: mrpOf(seeded), Quantity: 10, SourceReference: "GRN-0003",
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

// A new batch carries the maker printed on it (ruling c on the trader's receipt): the name defaults to
// the product's manufacturer, the licence has no default, each is bounded as the batch column, and an
// existing batch needs neither.
func TestReceivePurchasedStock_TheNewBatchCarriesItsPrintedMaker(t *testing.T) {
	t.Parallel()
	products, batches, movements := newFakeProductRepo(), newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	named, err := product.New(product.ID(ids.NewV7().String()), tid, actor, product.Spec{SKU: "RC-M", Name: "Test Drug", DosageForm: "Tablet",
		PackSize: "10", HSNCode: "3004", GSTRateBps: 500, Manufacturer: "Cipla Ltd"}, fixedNow)
	if err != nil {
		t.Fatalf("product.New: %v", err)
	}
	if err := products.Add(t.Context(), named); err != nil {
		t.Fatalf("products.Add: %v", err)
	}
	unnamed := seedProduct(t, products, tid, actor, "RC-U")
	h := command.NewReceivePurchasedStockHandler(products, batches, movements, sellabilitytest.Resolver(fixedNow),
		func() time.Time { return fixedNow }, testNewBatchID, testNewMovementID)
	base := command.ReceivePurchasedStockCommand{
		TenantID: tid, ProductID: named.ID(), ActorMembershipID: actor, BatchNumber: "LOT-T",
		ManufactureDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ExpiryDate: time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC),
		ManufacturingLicenceNumber: "MFG/GJ/777", MRPPaise: 12000, LandedRatePaise: 4000, Quantity: 10, SourceReference: "GRN-0001",
	}

	noLicence := base
	noLicence.ManufacturingLicenceNumber = ""
	_, err = h.Handle(t.Context(), noLicence)
	if got, ok := errors.AsType[*command.MakerError](err); !ok || *got != (command.MakerError{Field: "manufacturing_licence_number", Code: "required"}) {
		t.Fatalf("a new batch without its licence: got %v, want manufacturing_licence_number required", err)
	}
	noName := base
	noName.ProductID = unnamed.ID()
	_, err = h.Handle(t.Context(), noName)
	if got, ok := errors.AsType[*command.MakerError](err); !ok || *got != (command.MakerError{Field: "manufacturer_name", Code: "required"}) {
		t.Fatalf("a new batch of a product without a manufacturer: got %v, want manufacturer_name required", err)
	}
	for field, tooLong := range map[string]command.ReceivePurchasedStockCommand{
		"manufacturer_name": func() command.ReceivePurchasedStockCommand {
			c := base
			c.ManufacturerName = strings.Repeat("m", 201)
			return c
		}(),
		"manufacturing_licence_number": func() command.ReceivePurchasedStockCommand {
			c := base
			c.ManufacturingLicenceNumber = strings.Repeat("l", 101)
			return c
		}(),
	} {
		_, err = h.Handle(t.Context(), tooLong)
		if got, ok := errors.AsType[*command.MakerError](err); !ok || *got != (command.MakerError{Field: field, Code: "too_long"}) {
			t.Fatalf("an over-long %s: got %v, want %s too_long", field, err, field)
		}
	}
	if len(batches.Batches) != 0 {
		t.Fatalf("a refused receipt leaves no batch behind")
	}

	out, err := h.Handle(t.Context(), base)
	if err != nil {
		t.Fatalf("the name defaults to the product's manufacturer: %v", err)
	}
	b := batches.Batches[out.BatchID]
	if b.ManufacturerName() != "Cipla Ltd" || b.ManufacturingLicenceNumber() != "MFG/GJ/777" {
		t.Fatalf("maker %q %q, want the product's manufacturer and the line's licence", b.ManufacturerName(), b.ManufacturingLicenceNumber())
	}
	again := noLicence
	again.SourceReference = "GRN-0002"
	if _, err := h.Handle(t.Context(), again); err != nil {
		t.Fatalf("an existing batch needs no maker: %v", err)
	}
}
