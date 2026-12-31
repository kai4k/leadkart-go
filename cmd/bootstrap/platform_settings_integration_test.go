//go:build integration

package main

import (
	"context"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/cmd/bootstrap/seedtest"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
)

// The platform company is created by bootstrap, not registered through the API, so no
// tenant_registered event seeds its settings: bootstrap does, once, with the GST 2.0 slabs.
func TestSeedPlatformSettings_PlatformCompanyGetsItsGSTRates(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := startTestDB(t, ctx)
	const address = "platform-admin@bootstrap.test"
	if err := runOnce(ctx, db.SQL, address, "BootstrapTestPassword!2026", "Boot", "Strap"); err != nil {
		t.Fatalf("seed: %v", err)
	}

	for range 2 { // every deploy runs bootstrap again
		if err := seedPlatformSettings(ctx, db.SQL, db.Pool); err != nil {
			t.Fatalf("seed platform settings: %v", err)
		}
	}

	_, _, tenantID := seedtest.PlatformSuperAdminIDs(t, ctx, db, address)
	got, err := companysettingsadapters.NewSettingsRepository(db.Pool, pg.NewTransactor(db.Pool)).GetByID(ctx, tenancy.ID(tenantID))
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if got.Version() != 1 || len(got.Policy().Tax.GSTRates) != len(commercepolicy.GSTSlabsBps()) {
		t.Fatalf("platform settings = version %d with %d GST rates, want version 1 with %d", got.Version(), len(got.Policy().Tax.GSTRates), len(commercepolicy.GSTSlabsBps()))
	}
}
