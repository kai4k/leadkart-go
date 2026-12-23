//go:build integration

// arch-test:raw-sql-reason — goose schema-migration test: the constraints and privileges of
// identity.company_drug_licences are asserted against the SQL itself.
package pg_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
)

const insertDrugLicence = `INSERT INTO identity.company_drug_licences (tenant_id, id, forms, number,
	issuing_state_code, valid_from, valid_to, active, version, created_at, updated_at, created_by_membership_id)
	VALUES ($1, $2, $3::text[], $4, '27', '2026-01-01', '2027-01-01', true, 1, now(), now(), $5)`

func TestIdentityDrugLicencesMigration(t *testing.T) {
	t.Parallel()
	setup, db := documentsDB(t)
	ctx, cancel := context.WithTimeout(setup, time.Minute)
	defer cancel()
	tenant := uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO identity.tenants (id, slug, legal_name, display_name, status, created_at)
		VALUES ($1, $2, 'Licensed Co', 'Licensed', 'active', now())`, tenant, "licensed-"+tenant[:8]); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	insert := func(forms, number string) error {
		return appTx(ctx, t, db, tenant, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, insertDrugLicence, tenant, uuid.NewString(), forms, number, uuid.NewString())
			return err
		})
	}
	if err := insert("{20B,21B}", "MH-20B-1"); err != nil {
		t.Fatalf("insert: %v", err)
	}

	for _, forms := range []string{"{}", "{99}", "{20B,21B,20C,21C,20D}"} {
		if err := insert(forms, "MH-20B-2"); sqlState(err) != "23514" {
			t.Errorf("forms %s: err = %v, want check violation (23514)", forms, err)
		}
	}
	if err := insert("{20B}", "MH-20B-1"); sqlState(err) != "23505" {
		t.Errorf("second licence with the number: err = %v, want unique violation (23505)", err)
	}
	err := appTx(ctx, t, db, tenant, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM identity.company_drug_licences`)
		return err
	})
	if sqlState(err) != "42501" {
		t.Errorf("delete: err = %v, want permission denied (42501)", err)
	}

	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'identity' AND table_name = 'tenants' AND column_name = 'drug_licence_number'`).Scan(&columns); err != nil {
		t.Fatalf("columns: %v", err)
	}
	if columns != 0 {
		t.Error("identity.tenants still has drug_licence_number")
	}
}
