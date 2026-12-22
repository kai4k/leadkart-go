//go:build integration

// arch-test:raw-sql-reason — goose schema-migration test: the constraints and privileges of
// companysettings.document_settings are asserted against the SQL itself.
package pg_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCompanySettingsDocumentSettingsMigration(t *testing.T) {
	t.Parallel()
	setup, db := documentsDB(t)
	ctx, cancel := context.WithTimeout(setup, time.Minute)
	defer cancel()
	tenant, other := uuid.NewString(), uuid.NewString()
	exec := func(as, query string, args ...any) error {
		return appTx(ctx, t, db, as, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, query, args...)
			return err
		})
	}
	const insert = `INSERT INTO companysettings.document_settings (tenant_id, show_upi_qr, version, updated_at)
		VALUES ($1, $2, 0, now())`
	if err := exec(tenant, insert, tenant, false); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := exec(tenant, insert, tenant, false); sqlState(err) != "23505" {
		t.Errorf("second row of a company: err = %v, want unique violation (23505)", err)
	}
	if err := exec(other, insert, other, true); sqlState(err) != "23514" {
		t.Errorf("a QR with no UPI id: err = %v, want check violation (23514)", err)
	}
	if err := exec(other, insert, tenant, false); sqlState(err) != "42501" {
		t.Errorf("insert for another company: err = %v, want row security (42501)", err)
	}
	if err := exec(tenant, `DELETE FROM companysettings.document_settings`); sqlState(err) != "42501" {
		t.Errorf("delete: err = %v, want permission denied (42501)", err)
	}
}
