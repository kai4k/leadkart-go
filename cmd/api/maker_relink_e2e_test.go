//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the rig stops its router with the test; waits are waitFor (15s bound).

package main

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// countingLinker is Inventory's link-makers handler that counts the chunks it has handled.
type countingLinker struct {
	inner *inventorycommand.LinkMakersHandler
	runs  *atomic.Int64
}

func (c countingLinker) Handle(ctx context.Context, cmd inventorycommand.LinkMakersCommand) (inventorycommand.LinkMakersResult, error) {
	out, err := c.inner.Handle(ctx, cmd)
	if err == nil {
		c.runs.Add(1)
	}
	return out, err
}

func (c countingLinker) LinkWaiting(ctx context.Context, cmd inventorycommand.LinkWaitingCommand) (inventorycommand.LinkMakersResult, error) {
	return c.inner.LinkWaiting(ctx, cmd)
}

// heldMakerWorld imports a product that names supplier S9 as its maker while S9's own row is held (no
// name): the product lands at once, with no maker, and waits on the key. landSupplier fixes S9 in the
// inbox and retries it.
func (r *conformanceRig) heldMakerWorld(t *testing.T) (productID string, landSupplier func()) {
	t.Helper()
	c := catalogClient{f: r.f, owner: r.owner}
	sup := r.post(t, suppliersBulkURL, bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{
		ImportID: uuid.New(), FileName: "s.xlsx", LastChunk: true, Rows: []purchasecommand.ImportSupplierRow{
			{Key: "S9", Name: "", State: "27", DrugLicence: bulkDrugLicence}}})
	wantCatalogStates(t, "suppliers", sup, bulkimport.StateToFix)
	prod := c.products(t, uuid.New(), inventorycommand.ImportProductRow{Key: "P1", Name: "NEMOCIN 250", ManufacturerKey: "S9"})
	wantLanded(t, "the product that names the held maker", prod[0])
	return prod[0].ID, func() {
		row := openInboxRow(t, r.f, r.owner.AccessToken, "suppliers", "S9")
		wantLanded(t, "the retried supplier", fixAndRetry(t, r.f, r.owner.AccessToken, row, "/api/v1/purchase/suppliers/bulk/retry", "name", "Medisun Labs"))
	}
}

func (r *conformanceRig) manufacturerOf(t *testing.T, productID string) string {
	t.Helper()
	res := r.f.do(t, http.MethodGet, "/api/v1/inventory/products/"+productID, r.owner.AccessToken, nil)
	r.f.wantStatus(t, "read the product", res, http.StatusOK)
	return decodeInto[struct {
		Manufacturer string `json:"manufacturer"`
	}](t, res.body).Manufacturer
}

// The product that named a held maker lands without it; fixing the supplier in the inbox and retrying
// it lands the supplier, and Inventory's subscriber links the product's maker to it.
func TestE2E_ImportMakerRelink_AHeldMakerLandsAndTheProductIsLinked(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	productID, landSupplier := r.heldMakerWorld(t)
	if got := r.manufacturerOf(t, productID); got != "" {
		t.Fatalf("maker before the supplier landed = %q, want none", got)
	}
	landSupplier()
	waitFor(t, "the product's maker linked", func() bool { return r.manufacturerOf(t, productID) == "Medisun Labs" })
}

// A maker a person set by hand before the supplier landed is kept: the link never overwrites it.
func TestE2E_ImportMakerRelink_AMakerSetByHandIsKept(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	productID, landSupplier := r.heldMakerWorld(t)
	res := r.f.doWithHeaders(t, http.MethodPatch, "/api/v1/inventory/products/"+productID, r.owner.AccessToken,
		map[string]any{"manufacturer": "Hand Made Pharma"}, map[string]string{"X-Command-Id": uuid.NewString()})
	r.f.wantStatus(t, "set the maker by hand", res, http.StatusOK)
	before := r.relinks.Load()
	landSupplier()
	waitFor(t, "the relink to handle the supplier's chunk", func() bool { return r.relinks.Load() > before })
	if got := r.manufacturerOf(t, productID); got != "Hand Made Pharma" {
		t.Fatalf("maker after the supplier landed = %q, want the hand-set one kept", got)
	}
}

// heldMakerBatchWorld imports product P1, then a batch of it that names the held supplier S9 as its maker,
// with everything else printed: the batch lands incomplete with only the maker's name missing.
func (r *conformanceRig) heldMakerBatchWorld(t *testing.T) (batchID string, landSupplier func()) {
	t.Helper()
	c := catalogClient{f: r.f, owner: r.owner}
	sup := r.post(t, suppliersBulkURL, bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{
		ImportID: uuid.New(), FileName: "s.xlsx", LastChunk: true, Rows: []purchasecommand.ImportSupplierRow{
			{Key: "S9", Name: "", State: "27", DrugLicence: bulkDrugLicence}}})
	wantCatalogStates(t, "suppliers", sup, bulkimport.StateToFix)
	wantLanded(t, "the product", c.products(t, uuid.New(), inventorycommand.ImportProductRow{Key: "P1", Name: "NEMOCIN 250"})[0])
	got := c.batches(t, uuid.New(), inventorycommand.ImportBatchRow{Key: "B1", ProductKey: "P1", BatchNumber: "NB1", Expiry: "2099-03",
		MRP: "120.50", PurchasePrice: "80", OpeningStock: "10", ManufacturerKey: "S9", ManufacturingLicenceNumber: "ML-1"})
	if got[0].State != bulkimport.StateIncomplete {
		t.Fatalf("the batch that names the held maker = %+v, want incomplete", got[0])
	}
	return got[0].ID, func() {
		row := openInboxRow(t, r.f, r.owner.AccessToken, "suppliers", "S9")
		wantLanded(t, "the retried supplier", fixAndRetry(t, r.f, r.owner.AccessToken, row, "/api/v1/purchase/suppliers/bulk/retry", "name", "Medisun Labs"))
	}
}

type batchMakerView struct {
	ManufacturerName *string `json:"manufacturer_name"`
	SupplierID       *string `json:"supplier_id"`
	MissingFields    []struct {
		Field string `json:"field"`
	} `json:"missing_fields"`
}

func (r *conformanceRig) batchOf(t *testing.T, batchID string) batchMakerView {
	t.Helper()
	res := r.f.do(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, r.owner.AccessToken, nil)
	r.f.wantStatus(t, "read the batch", res, http.StatusOK)
	return decodeInto[batchMakerView](t, res.body)
}

// A batch that named a held maker lands incomplete (the maker's name is its one gap); fixing the supplier in
// the inbox and retrying it sets the batch's supplier and maker as the import would have, and the batch is
// complete.
func TestE2E_ImportMakerRelink_BatchIsCompleteOnceItsHeldMakerLands(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	batchID, landSupplier := r.heldMakerBatchWorld(t)
	before := r.batchOf(t, batchID)
	if before.SupplierID != nil || len(before.MissingFields) != 1 || before.MissingFields[0].Field != "manufacturer_name" {
		t.Fatalf("batch before the supplier landed = %+v, want no supplier and only manufacturer_name missing", before)
	}
	landSupplier()
	waitFor(t, "the batch's maker linked", func() bool {
		b := r.batchOf(t, batchID)
		return b.ManufacturerName != nil && *b.ManufacturerName == "Medisun Labs" && b.SupplierID != nil
	})
	if after := r.batchOf(t, batchID); len(after.MissingFields) != 0 {
		t.Fatalf("batch after the link has gaps %+v, want complete", after.MissingFields)
	}
}

// A maker a person named on the batch by hand before the supplier landed is kept, and no supplier is linked.
func TestE2E_ImportMakerRelink_BatchMakerNamedByHandIsKept(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	batchID, landSupplier := r.heldMakerBatchWorld(t)
	res := r.f.doWithHeaders(t, http.MethodPatch, "/api/v1/inventory/batches/"+batchID, r.owner.AccessToken,
		map[string]any{"manufacturer_name": "Hand Made Pharma"}, map[string]string{"X-Command-Id": uuid.NewString()})
	r.f.wantStatus(t, "name the maker by hand", res, http.StatusOK)
	before := r.relinks.Load()
	landSupplier()
	waitFor(t, "the relink to handle the supplier's chunk", func() bool { return r.relinks.Load() > before })
	after := r.batchOf(t, batchID)
	if after.ManufacturerName == nil || *after.ManufacturerName != "Hand Made Pharma" || after.SupplierID != nil {
		t.Fatalf("batch after the supplier landed = %+v, want the hand-named maker kept and no supplier", after)
	}
}
