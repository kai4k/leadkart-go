package bridges

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product/producttest"
)

// A purchase line taxes with the product's GST rate: a product imported without one is refused
// with the one missing_field problem, action purchasing (preflight H2), never stamped at 0%. A
// missing HSN alone does not stop it.
func TestPurchaseProducts_AProductWithoutAGSTRateCannotBePurchased(t *testing.T) {
	t.Parallel()
	repo := producttest.NewFakeRepository()
	tid := tenant.ID(uuid.NewString())
	p, err := product.NewImported(product.ID(uuid.NewString()), tid, "", uuid.New(), product.ImportSpec{SKU: "IMP-1", Name: "Imported"}, time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}

	_, err = PurchaseProducts{Products: repo}.Product(t.Context(), tid, p.ID().String())
	gap, ok := errors.AsType[*completeness.MissingError](err)
	if !ok {
		t.Fatalf("err = %v, want a *completeness.MissingError", err)
	}
	want := completeness.MissingError{Kind: completeness.KindProduct, RecordID: p.ID().String(), RecordName: "Imported",
		Field: "gst_rate", Action: completeness.ActionPurchasing}
	if *gap != want {
		t.Fatalf("gap = %+v, want %+v", *gap, want)
	}
}
