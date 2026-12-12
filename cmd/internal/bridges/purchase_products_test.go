package bridges

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product/producttest"
)

// The bridge answers the catalogue as it is: a product imported without a GST rate is GSTRateSet false
// (never a 0% rate), and Purchase's app layer refuses the line (preflight H2).
func TestPurchaseProducts_AProductWithoutAGSTRateIsAnsweredUnset(t *testing.T) {
	t.Parallel()
	repo := producttest.NewFakeRepository()
	tid := tenant.ID(uuid.NewString())
	p, err := product.NewImported(product.ID(uuid.NewString()), tid, "", uuid.New(), testOrigin(), product.ImportSpec{SKU: "IMP-1", Name: "Imported"}, time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}

	got, err := PurchaseProducts{Products: repo}.Product(t.Context(), tid, p.ID().String())
	if err != nil {
		t.Fatal(err)
	}
	if got.GSTRateSet || got.GSTRateBps != 0 || got.Name != "Imported" {
		t.Fatalf("facts = %+v, want the name and no rate", got)
	}
}
