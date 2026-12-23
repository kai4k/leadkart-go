//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the rig stops its router with the test; waits are waitFor (15s bound).

package ports_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// The product that named a held maker lands without it; fixing the supplier in the inbox and retrying
// it lands the supplier, and Inventory's subscriber links the product's maker to it.
func TestHTTP_ImportMakerRelink_AHeldMakerLandsAndTheProductIsLinked(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	productID, landSupplier := r.HeldMakerWorld(t)
	if got := r.ManufacturerOf(t, productID); got != "" {
		t.Fatalf("maker before the supplier landed = %q, want none", got)
	}
	landSupplier()
	hosttest.WaitFor(t, "the product's maker linked", func() bool { return r.ManufacturerOf(t, productID) == "Medisun Labs" })
}

// A maker a person set by hand before the supplier landed is kept: the link never overwrites it.
func TestHTTP_ImportMakerRelink_AMakerSetByHandIsKept(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	productID, landSupplier := r.HeldMakerWorld(t)
	res := r.F.DoWithHeaders(t, http.MethodPatch, "/api/v1/inventory/products/"+productID, r.Owner.AccessToken,
		map[string]any{"manufacturer": "Hand Made Pharma"}, map[string]string{"X-Command-Id": uuid.NewString()})
	r.F.WantStatus(t, "set the maker by hand", res, http.StatusOK)
	before := r.Relinks.Load()
	landSupplier()
	hosttest.WaitFor(t, "the relink to handle the supplier's chunk", func() bool { return r.Relinks.Load() > before })
	if got := r.ManufacturerOf(t, productID); got != "Hand Made Pharma" {
		t.Fatalf("maker after the supplier landed = %q, want the hand-set one kept", got)
	}
}

// A batch that named a held maker lands incomplete (the maker's name is its one gap); fixing the supplier in
// the inbox and retrying it sets the batch's supplier and maker as the import would have, and the batch is
// complete.
func TestHTTP_ImportMakerRelink_BatchIsCompleteOnceItsHeldMakerLands(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	batchID, landSupplier := r.HeldMakerBatchWorld(t)
	before := r.BatchOf(t, batchID)
	if before.SupplierID != nil || len(before.MissingFields) != 1 || before.MissingFields[0].Field != "manufacturer_name" {
		t.Fatalf("batch before the supplier landed = %+v, want no supplier and only manufacturer_name missing", before)
	}
	landSupplier()
	hosttest.WaitFor(t, "the batch's maker linked", func() bool {
		b := r.BatchOf(t, batchID)
		return b.ManufacturerName != nil && *b.ManufacturerName == "Medisun Labs" && b.SupplierID != nil
	})
	if after := r.BatchOf(t, batchID); len(after.MissingFields) != 0 {
		t.Fatalf("batch after the link has gaps %+v, want complete", after.MissingFields)
	}
}

// A maker a person named on the batch by hand before the supplier landed is kept, and no supplier is linked.
func TestHTTP_ImportMakerRelink_BatchMakerNamedByHandIsKept(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	batchID, landSupplier := r.HeldMakerBatchWorld(t)
	res := r.F.DoWithHeaders(t, http.MethodPatch, "/api/v1/inventory/batches/"+batchID, r.Owner.AccessToken,
		map[string]any{"manufacturer_name": "Hand Made Pharma"}, map[string]string{"X-Command-Id": uuid.NewString()})
	r.F.WantStatus(t, "name the maker by hand", res, http.StatusOK)
	before := r.Relinks.Load()
	landSupplier()
	hosttest.WaitFor(t, "the relink to handle the supplier's chunk", func() bool { return r.Relinks.Load() > before })
	after := r.BatchOf(t, batchID)
	if after.ManufacturerName == nil || *after.ManufacturerName != "Hand Made Pharma" || after.SupplierID != nil {
		t.Fatalf("batch after the supplier landed = %+v, want the hand-named maker kept and no supplier", after)
	}
}
