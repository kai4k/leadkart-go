//go:build integration

package hosttest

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
func (r *ConformanceRig) HeldMakerWorld(t *testing.T) (productID string, landSupplier func()) {
	t.Helper()
	c := CatalogClient{F: r.F, Owner: r.Owner}
	sup := r.Post(t, SuppliersBulkURL, bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{
		ImportID: uuid.New(), FileName: "s.xlsx", LastChunk: true, Rows: []purchasecommand.ImportSupplierRow{
			{Key: "S9", Name: "", State: "27", DrugLicence: BulkDrugLicence}}})
	WantCatalogStates(t, "suppliers", sup, bulkimport.StateToFix)
	prod := c.Products(t, uuid.New(), inventorycommand.ImportProductRow{Key: "P1", Name: "NEMOCIN 250", ManufacturerKey: "S9"})
	WantLanded(t, "the product that names the held maker", prod[0])
	return prod[0].ID, func() {
		row := OpenInboxRow(t, r.F, r.Owner.AccessToken, "suppliers", "S9")
		WantLanded(t, "the retried supplier", FixAndRetry(t, r.F, r.Owner.AccessToken, row, "/api/v1/purchase/suppliers/bulk/retry", "name", "Medisun Labs"))
	}
}

func (r *ConformanceRig) ManufacturerOf(t *testing.T, productID string) string {
	t.Helper()
	res := r.F.Do(t, http.MethodGet, "/api/v1/inventory/products/"+productID, r.Owner.AccessToken, nil)
	r.F.WantStatus(t, "read the product", res, http.StatusOK)
	return DecodeInto[struct {
		Manufacturer string `json:"manufacturer"`
	}](t, res.Body).Manufacturer
}

// heldMakerBatchWorld imports product P1, then a batch of it that names the held supplier S9 as its maker,
// with everything else printed: the batch lands incomplete with only the maker's name missing.
func (r *ConformanceRig) HeldMakerBatchWorld(t *testing.T) (batchID string, landSupplier func()) {
	t.Helper()
	c := CatalogClient{F: r.F, Owner: r.Owner}
	sup := r.Post(t, SuppliersBulkURL, bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{
		ImportID: uuid.New(), FileName: "s.xlsx", LastChunk: true, Rows: []purchasecommand.ImportSupplierRow{
			{Key: "S9", Name: "", State: "27", DrugLicence: BulkDrugLicence}}})
	WantCatalogStates(t, "suppliers", sup, bulkimport.StateToFix)
	WantLanded(t, "the product", c.Products(t, uuid.New(), inventorycommand.ImportProductRow{Key: "P1", Name: "NEMOCIN 250"})[0])
	got := c.Batches(t, uuid.New(), inventorycommand.ImportBatchRow{Key: "B1", ProductKey: "P1", BatchNumber: "NB1", Expiry: "2099-03",
		MRP: "120.50", PurchasePrice: "80", OpeningStock: "10", ManufacturerKey: "S9", ManufacturingLicenceNumber: "ML-1"})
	if got[0].State != bulkimport.StateIncomplete {
		t.Fatalf("the batch that names the held maker = %+v, want incomplete", got[0])
	}
	return got[0].ID, func() {
		row := OpenInboxRow(t, r.F, r.Owner.AccessToken, "suppliers", "S9")
		WantLanded(t, "the retried supplier", FixAndRetry(t, r.F, r.Owner.AccessToken, row, "/api/v1/purchase/suppliers/bulk/retry", "name", "Medisun Labs"))
	}
}

type batchMakerView struct {
	ManufacturerName *string `json:"manufacturer_name"`
	SupplierID       *string `json:"supplier_id"`
	MissingFields    []struct {
		Field string `json:"field"`
	} `json:"missing_fields"`
}

func (r *ConformanceRig) BatchOf(t *testing.T, batchID string) batchMakerView {
	t.Helper()
	res := r.F.Do(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, r.Owner.AccessToken, nil)
	r.F.WantStatus(t, "read the batch", res, http.StatusOK)
	return DecodeInto[batchMakerView](t, res.Body)
}
