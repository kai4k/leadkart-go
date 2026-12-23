//go:build integration

// arch-test:raw-sql-reason — goose schema-migration test: raw inserts are the only way to prove the
// database itself refuses a rate the domain already refuses.
package pg_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const gstSlabChecksMigration = 20261130080007

// GST 2.0 in the schema: every GST-rate column takes only 0, 500, 1800 and 4000. A raw insert at the
// retired 12% is refused by the database (23514), a slab is taken; the Down restores the old bounds and
// the Up runs again.
func TestMigration_GSTRateColumnsTakeOnlyTheSlabs(t *testing.T) {
	t.Parallel()
	dsn := startPostgres(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := pg.EnsureGooseDialect(); err != nil {
		t.Fatalf("dialect: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	dir := migrationsDir(t)
	if err := goose.UpToContext(ctx, db, dir, gstSlabChecksMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	at := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	tenantID := seedTenant(ctx, t, db, "gst-slabs", at)

	inserts := map[string]func(rate int) error{
		"inventory.products": func(rate int) error {
			_, err := db.ExecContext(ctx, `INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, created_at, updated_at, created_by_membership_id)
				VALUES ($1, $2, $3, 'Drug', 'Tablet', '10', '3004', $4, $5, $5, gen_random_uuid())`, uuid.NewString(), tenantID, "SKU-"+uuid.NewString()[:8], rate, at)
			return err
		},
		"companysettings.gst_rates": func(rate int) error {
			_, err := db.ExecContext(ctx, `INSERT INTO companysettings.gst_rates (id, tenant_id, rate_bps, label, confirmed_by, confirmed_on, active, created_at)
				VALUES ($1, $2, $3, $4, 'A', '2026-10-30', true, $5)`, uuid.NewString(), tenantID, rate, "GST "+uuid.NewString()[:8], at)
			return err
		},
		"purchase.materials": func(rate int) error {
			name := "Carton " + uuid.NewString()[:8]
			_, err := db.ExecContext(ctx, `INSERT INTO purchase.materials (id, tenant_id, name, name_key, unit, gst_rate_bps, version, created_at, updated_at, created_by_membership_id)
				VALUES ($1, $2, $3, lower($3), 'nos', $4, 0, $5, $5, $6)`, uuid.NewString(), tenantID, name, rate, at, uuid.NewString())
			return err
		},
		"shared.product_category_gst_defaults": func(rate int) error {
			_, err := db.ExecContext(ctx, `UPDATE shared.product_category_gst_defaults SET default_gst_rate_bps = $1 WHERE category = 'General'`, rate)
			return err
		},
	}
	for table, insert := range inserts {
		for _, rate := range []int{1200, 2800, 4001, -1} {
			if err := insert(rate); !isCheckViolation(err) {
				t.Errorf("%s at %d: %v, want a check violation", table, rate, err)
			}
		}
		for _, rate := range []int{0, 500, 1800, 4000} {
			if err := insert(rate); err != nil {
				t.Errorf("%s at the slab %d: %v", table, rate, err)
			}
		}
	}
	// the seeded category defaults are slabs too (the retired 12% became the medicines' 5%)
	var odd int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM shared.product_category_gst_defaults WHERE default_gst_rate_bps NOT IN (0, 500, 1800, 4000)`).Scan(&odd); err != nil || odd != 0 {
		t.Errorf("category defaults off the slabs: %d, %v", odd, err)
	}

	if err := goose.DownToContext(ctx, db, dir, gstSlabChecksMigration-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, gstSlabChecksMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

func isCheckViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514"
}
