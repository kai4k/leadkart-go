//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared
//   pgtest container (per-package); pgxpool internal conn timeouts +
//   package-level `task ci:test:int -timeout=15m` already bound execution.
//   Per-test context.WithTimeout would be belt-and-suspenders against the
//   shared-pool + parallel-with-RLS canon shape.
//
//
// SQL-contract coverage (ADR 0062): SQLSTATE 23505 on
// uq_products_tenant_sku → [product.ErrSKUTaken].
//
// Outbox-emission coverage lives in outbox_forwarder_integration_test.go;
// business-rule + round-trip coverage in per-aggregate fakes.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/stretchr/testify/require"
)

// TestProductRepository_Add_DuplicateSKU_ReturnsErrSKUTaken verifies that
// SQLSTATE 23505 on uq_products_tenant_sku surfaces as [product.ErrSKUTaken].
func TestProductRepository_Add_DuplicateSKU_ReturnsErrSKUTaken(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	tx := pg.NewTransactor(pool)
	products := adapters.NewProductRepository(pool, tx)
	actor := memberid.ID(ids.NewV7().String())

	spec := product.Spec{
		SKU: "DUP-1", Name: "First",
		DosageForm: "Tablet", PackSize: "10",
		HSNCode: "3004", GSTRateBps: 500,
	}
	first, _ := product.New(product.ID(ids.NewV7().String()), tid, actor, spec, fixedNow)
	if err := products.Add(ctx, first); err != nil {
		t.Fatalf("first Add: %v", err)
	}
	second, _ := product.New(product.ID(ids.NewV7().String()), tid, actor, spec, fixedNow)
	err := products.Add(ctx, second)
	if !errors.Is(err, product.ErrSKUTaken) {
		t.Fatalf("want ErrSKUTaken, got %v", err)
	}
}

// A SKU never frees up (old invoices print it): an INACTIVE holder is reported as
// [product.ErrSKUTakenByInactive], an active one as [product.ErrSKUTaken] (ADR 0073 addendum).
func TestProductRepository_Add_SKUHeldByInactiveProduct_ReturnsErrSKUTakenByInactive(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	products := adapters.NewProductRepository(pool, pg.NewTransactor(pool))
	actor := memberid.ID(ids.NewV7().String())
	spec := product.Spec{SKU: "OLD-1", Name: "First", DosageForm: "Tablet", PackSize: "10", HSNCode: "3004", GSTRateBps: 500}
	first, _ := product.New(product.ID(ids.NewV7().String()), tid, actor, spec, fixedNow)
	if err := products.Add(ctx, first); err != nil {
		t.Fatalf("first Add: %v", err)
	}
	second, _ := product.New(product.ID(ids.NewV7().String()), tid, actor, spec, fixedNow)
	if err := products.Add(ctx, second); !errors.Is(err, product.ErrSKUTaken) {
		t.Fatalf("active holder: got %v want ErrSKUTaken", err)
	}
	if err := products.UpdateByID(ctx, tid, first.ID(), func(p *product.Product) (bool, error) {
		return true, p.Deactivate(actor, fixedNow)
	}); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	third, _ := product.New(product.ID(ids.NewV7().String()), tid, actor, spec, fixedNow)
	if err := products.Add(ctx, third); !errors.Is(err, product.ErrSKUTakenByInactive) {
		t.Fatalf("inactive holder: got %v want ErrSKUTakenByInactive", err)
	}
}

// A nil-rated product (0 bps) is stored as a rate, not as "no rate".
func TestProductRepository_KeepsAZeroGSTRate(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	products := adapters.NewProductRepository(pool, pg.NewTransactor(pool))

	p, err := product.New(product.ID(ids.NewV7().String()), tid, memberid.ID(ids.NewV7().String()), product.Spec{
		SKU: "NIL-1", Name: "Nil rated", DosageForm: "Tablet", PackSize: "10", HSNCode: "3004", GSTRateID: uuid.NewString(),
	}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, products.Add(ctx, p))

	got, err := products.GetByID(ctx, tid, p.ID())
	require.NoError(t, err)
	bps, has := got.GSTRateBps()
	require.True(t, has)
	require.Zero(t, bps)
}
