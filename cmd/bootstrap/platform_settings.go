package main

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/command"
)

// seedPlatformSettings gives the platform company its company settings (GST rates included).
// A registered company gets them from the tenant_registered subscriber; bootstrap publishes no
// such event, which would also open a lead account for LeadKart itself. Idempotent: stored
// settings are left alone, so a re-run also completes a run that stopped here.
func seedPlatformSettings(ctx context.Context, db *sql.DB, pool *pgxpool.Pool) error {
	var tenantID string
	if err := db.QueryRowContext(ctx, `SELECT id FROM identity.tenants WHERE slug = $1`, platformTenantSlug).Scan(&tenantID); err != nil {
		return fmt.Errorf("find the platform company: %w", err)
	}
	settings := companysettingsadapters.NewSettingsRepository(pool, pg.NewTransactor(pool))
	seed := command.NewSeedSettingsHandler(settings, func() time.Time { return time.Now().UTC() })
	if _, err := seed.Handle(ctx, command.SeedSettingsCommand{TenantID: tenancy.ID(tenantID)}); err != nil {
		return fmt.Errorf("platform company: %w", err)
	}
	return nil
}
