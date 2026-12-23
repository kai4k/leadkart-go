//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against a per-test container whose startup is bounded in startPostgres.
// arch-test:raw-sql-reason — goose schema-migration test: raw inserts are the only way to put rows
// under constraints, a trigger and a Down that must refuse them.
package pg_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"
)

const (
	creditApplicationsKept   = 20261215000002
	beforeCreditApplications = 20261214300003
)

// creditFixture is one company with one supplier, written as the owner.
type creditFixture struct {
	tenant, supplier string
}

func newCreditFixture(ctx context.Context, t *testing.T, db *sql.DB) creditFixture {
	t.Helper()
	f := creditFixture{tenant: uuid.NewString(), supplier: uuid.NewString()}
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	exec(ctx, t, db, `INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, created_at, updated_at, created_by_membership_id)
		VALUES ($1, $2, 'Acme', 'manufacturer', '27', $3, $3, $4)`, f.supplier, f.tenant, now, uuid.NewString())
	return f
}

// ownerErr runs q as the owner with the foreign keys skipped and answers its failure, so a CHECK is reached
// and not the key in front of it.
func ownerErr(ctx context.Context, t *testing.T, db *sql.DB, q string, args ...any) error {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	_, err = tx.ExecContext(ctx, q, args...)
	return err
}

// ownerRow runs q with the foreign keys skipped (the rows' other parents are not the point).
func ownerRow(ctx context.Context, t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatalf("replica: %v (rollback: %v)", err, tx.Rollback())
	}
	if _, err := tx.ExecContext(ctx, q, args...); err != nil {
		t.Fatalf("exec %.60s: %v (rollback: %v)", q, err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func (f creditFixture) payment(ctx context.Context, t *testing.T, db *sql.DB, amount, onAccount int64, cancelled bool) string {
	t.Helper()
	id, now := uuid.NewString(), time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	q := `INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, paid_on, on_account_paise, created_at, created_by_membership_id)
		VALUES ($1, $2, (SELECT coalesce(max(number_seq), 0) + 1 FROM purchase.supplier_payments), $3, $4, 'neft', '2026-12-14', $5, $6, $7)`
	args := []any{id, f.tenant, f.supplier, amount, onAccount, now, uuid.NewString()}
	if cancelled {
		q = `INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, paid_on, on_account_paise, created_at, created_by_membership_id,
			cancelled_at, cancel_reason, cancelled_by_membership_id)
			VALUES ($1, $2, (SELECT coalesce(max(number_seq), 0) + 1 FROM purchase.supplier_payments), $3, $4, 'neft', '2026-12-14', $5, $6, $7, $6, 'wrong supplier', $7)`
	}
	ownerRow(ctx, t, db, q, args...)
	return id
}

func (f creditFixture) opening(ctx context.Context, t *testing.T, db *sql.DB, kind string, open int64) string {
	t.Helper()
	id, now := uuid.NewString(), time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	due, terms := "2026-12-01", 30
	if kind == "on_account" {
		due, terms = "2026-11-01", 0
	}
	ownerRow(ctx, t, db, `INSERT INTO purchase.opening_payables (id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days,
		open_paise, outstanding_paise, import_id, created_at, updated_at, created_by_membership_id)
		VALUES ($1, $2, $3, $4, $11, '2026-11-01', $5, $6, $7, $7, $8, $9, $9, $10)`,
		id, f.tenant, f.supplier, kind, due, terms, open, uuid.NewString(), now, uuid.NewString(), "N-"+id)
	return id
}

func (f creditFixture) issuedNote(ctx context.Context, t *testing.T, db *sql.DB, amount, unapplied int64) string {
	t.Helper()
	id, now := uuid.NewString(), time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	ownerRow(ctx, t, db, `INSERT INTO purchase.debit_notes (id, tenant_id, number_seq, supplier_id, reason, lines, taxable_paise, amount_paise,
		created_at, created_by_membership_id, status, requested_at, unapplied_paise)
		VALUES ($1, $2, (SELECT coalesce(max(number_seq), 0) + 1 FROM purchase.debit_notes), $3, 'damaged', '[]', $4, $4, $5, $6, 'issued', $5, $7)`,
		id, f.tenant, f.supplier, amount, now, uuid.NewString(), unapplied)
	return id
}

// appStatementState runs q in its own transaction as leadkart_app inside the tenant and answers the failure's SQLSTATE
// ("" when it passed). The transaction is rolled back, so each statement meets a clean table.
func appStatementState(ctx context.Context, t *testing.T, conn *pgx.Conn, tenant, q string, args ...any) (string, string) {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, q, args...)
	if err == nil {
		return "", ""
	}
	return stateOf(t, err), err.Error()
}

const insertApplication = `INSERT INTO purchase.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id,
	amount_paise, reverses_id, reason, applied_on, created_at, created_by_membership_id, operator_person_id)
	VALUES ($1, $2, $3, 'payment', $4, 'bill', $5, 100, $6, $7, '2026-12-14', now(), $8, $9)`

func TestPurchaseCreditApplicationsMigration_AppendOnlyAndChecks(t *testing.T) {
	t.Parallel()
	dsn := startPostgres(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	createAppRole(t, db)
	applyMigrations(t, dsn)
	ctx := t.Context()
	f := newCreditFixture(ctx, t, db)
	conn := appRoleConn(t, dsn)

	first, src, tgt, by := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	// the one application the later cases build on is committed as the app role
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, f.tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, insertApplication, first, f.tenant, f.supplier, src, tgt, nil, "", by, nil); err != nil {
		t.Fatalf("insert an application as the app role: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	reversal := func(id, reverses, reason, member string, operator any) (string, string) {
		var by, rev any
		if reverses != "" {
			rev = reverses
		}
		if member != "" {
			by = member
		}
		return appStatementState(ctx, t, conn, f.tenant, insertApplication, id, f.tenant, f.supplier, src, tgt, rev, reason, by, operator)
	}
	for _, c := range []struct {
		name, want, constraint string
		got                    func() (string, string)
	}{
		{"UPDATE is refused to the role", "42501", "", func() (string, string) {
			return appStatementState(ctx, t, conn, f.tenant, `UPDATE purchase.credit_applications SET amount_paise = 1 WHERE id = $1`, first)
		}},
		{"DELETE is refused to the role", "42501", "", func() (string, string) {
			return appStatementState(ctx, t, conn, f.tenant, `DELETE FROM purchase.credit_applications WHERE id = $1`, first)
		}},
		{"a reversal with a reason passes", "", "", func() (string, string) {
			return reversal(uuid.NewString(), first, "keyed twice", by, nil)
		}},
		{"a second row naming the same reverses_id", "23505", "uq_purchase_credit_applications_reverses", func() (string, string) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, f.tenant); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, insertApplication, uuid.NewString(), f.tenant, f.supplier, src, tgt, first, "one", by, nil); err != nil {
				t.Fatalf("first reversal: %v", err)
			}
			_, err = tx.Exec(ctx, insertApplication, uuid.NewString(), f.tenant, f.supplier, src, tgt, first, "two", by, nil)
			if err == nil {
				return "", "the second reversal was accepted"
			}
			return stateOf(t, err), err.Error()
		}},
		{"a reversal without a reason", "23514", "purchase_credit_applications_reversal_reason_check", func() (string, string) { return reversal(uuid.NewString(), first, "", by, nil) }},
		{"a reason without a reversal", "23514", "purchase_credit_applications_reversal_reason_check", func() (string, string) { return reversal(uuid.NewString(), "", "why", by, nil) }},
		{"a reversal of nothing", "23503", "fk_purchase_credit_applications_reverses", func() (string, string) { return reversal(uuid.NewString(), uuid.NewString(), "r", by, nil) }},
		{"both authors", "23514", "purchase_credit_applications_author_check", func() (string, string) { return reversal(uuid.NewString(), "", "", by, uuid.NewString()) }},
		{"no author", "23514", "purchase_credit_applications_author_check", func() (string, string) { return reversal(uuid.NewString(), "", "", "", nil) }},
		{"a source applied to itself", "23514", "purchase_credit_applications_distinct_check", func() (string, string) {
			return appStatementState(ctx, t, conn, f.tenant, insertApplication, uuid.NewString(), f.tenant, f.supplier, src, src, nil, "", by, nil)
		}},
	} {
		got, msg := c.got()
		if got != c.want || !strings.Contains(msg, c.constraint) {
			t.Errorf("%s: SQLSTATE %q (%s), want %q naming %q", c.name, got, msg, c.want, c.constraint)
		}
	}
}

func stateOf(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		return ""
	}
	if pe, ok := err.(interface{ SQLState() string }); ok { //nolint:errorlint // pgconn.PgError carries it
		return pe.SQLState()
	}
	t.Fatalf("not a database error: %v", err)
	return ""
}

func TestPurchaseCreditApplicationsMigration_OpeningAppliedAddsUp(t *testing.T) {
	t.Parallel()
	ctx, db, _ := openingMigrationDB(t, creditApplicationsKept)
	f := newCreditFixture(ctx, t, db)

	credit := f.opening(ctx, t, db, "on_account", -10000)
	// the settlement moves, and the trigger (F2) lets applied_paise move with it
	exec(ctx, t, db, `UPDATE purchase.opening_payables SET applied_paise = 4000, outstanding_paise = -6000, version = version + 1, updated_at = now() WHERE id = $1`, credit)

	bill := f.opening(ctx, t, db, "bill", 10000)
	_, err := db.ExecContext(ctx, `UPDATE purchase.opening_payables SET applied_paise = 4000, outstanding_paise = 14000 WHERE id = $1`, bill)
	if err == nil || !strings.Contains(err.Error(), "purchase_opening_payables_applied_check") {
		t.Errorf("applied on a payable that owes: %v, want purchase_opening_payables_applied_check", err)
	}
	_, err = db.ExecContext(ctx, `UPDATE purchase.opening_payables SET applied_paise = 5000 WHERE id = $1`, credit)
	if err == nil || !strings.Contains(err.Error(), "purchase_opening_payables_adds_up_check") {
		t.Errorf("applied without its outstanding: %v, want purchase_opening_payables_adds_up_check", err)
	}
	_, err = db.ExecContext(ctx, `UPDATE purchase.opening_payables SET open_paise = -1 WHERE id = $1`, credit)
	if err == nil || !strings.Contains(err.Error(), "imported values are written once") {
		t.Errorf("an imported value: %v, want the trigger's refusal", err)
	}
}

func TestPurchaseCreditApplicationsMigration_SupplierOnAccountReadsStoredCredit(t *testing.T) {
	t.Parallel()
	ctx, db, _ := openingMigrationDB(t, creditApplicationsKept)
	f := newCreditFixture(ctx, t, db)

	f.payment(ctx, t, db, 8000, 3000, false)
	f.payment(ctx, t, db, 5000, 5000, true) // cancelled: its money no longer counts
	f.opening(ctx, t, db, "on_account", -2000)
	f.opening(ctx, t, db, "bill", 9000) // owed, not credit
	f.issuedNote(ctx, t, db, 1000, 700) // the unapplied part counts
	f.issuedNote(ctx, t, db, 1000, 0)   // fully applied
	other := newCreditFixture(ctx, t, db)
	other.payment(ctx, t, db, 100, 100, false)

	var got int64
	if err := db.QueryRowContext(ctx, `SELECT purchase.supplier_on_account_paise($1, $2)`, f.tenant, f.supplier).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != 5700 {
		t.Errorf("supplier_on_account_paise = %d, want 5700", got)
	}
}

// A payment cancelled keeps its number but must be whole; a note applies only while issued and bill-less.
func TestPurchaseCreditApplicationsMigration_StoredColumnChecks(t *testing.T) {
	t.Parallel()
	ctx, db, _ := openingMigrationDB(t, creditApplicationsKept)
	f := newCreditFixture(ctx, t, db)

	pay := f.payment(ctx, t, db, 8000, 8000, false)
	_, err := db.ExecContext(ctx, `UPDATE purchase.supplier_payments SET cancelled_at = now() WHERE id = $1`, pay)
	if err == nil || !strings.Contains(err.Error(), "purchase_supplier_payments_cancelled_check") {
		t.Errorf("cancelled without author and reason: %v", err)
	}
	// the author is a member or the operator person (ADR 0080), exactly one, and only on a cancelled payment
	for _, c := range []struct{ name, set string }{
		{"cancelled with no author", `cancelled_at = now(), cancel_reason = 'x'`},
		{"cancelled by both a member and the operator person", `cancelled_at = now(), cancel_reason = 'x',
			cancelled_by_membership_id = gen_random_uuid(), cancelled_by_operator_person_id = gen_random_uuid()`},
		{"an operator author on a payment that stands", `cancelled_by_operator_person_id = gen_random_uuid()`},
	} {
		_, err := db.ExecContext(ctx, `UPDATE purchase.supplier_payments SET `+c.set+` WHERE id = $1`, pay)
		if err == nil || !strings.Contains(err.Error(), "purchase_supplier_payments_cancelled_check") {
			t.Errorf("%s: %v, want purchase_supplier_payments_cancelled_check", c.name, err)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE purchase.supplier_payments SET cancelled_at = now(), cancel_reason = 'x',
		cancelled_by_operator_person_id = gen_random_uuid() WHERE id = $1`, pay); err != nil {
		t.Errorf("cancelled by the operator person: %v", err)
	}
	part := f.payment(ctx, t, db, 8000, 3000, false)
	_, err = db.ExecContext(ctx, `UPDATE purchase.supplier_payments SET cancelled_at = now(), cancel_reason = 'x', cancelled_by_membership_id = $2 WHERE id = $1`, part, uuid.NewString())
	if err == nil || !strings.Contains(err.Error(), "purchase_supplier_payments_cancelled_whole_check") {
		t.Errorf("cancelled while part applied: %v", err)
	}
	note := f.issuedNote(ctx, t, db, 1000, 0)
	for _, c := range []struct{ name, set string }{
		{"unapplied above the amount", `unapplied_paise = 1001`},
		{"unapplied on a note that names a bill", `bill_id = gen_random_uuid(), unapplied_paise = 10`},
		{"unapplied on a note that is not issued", `status = 'pending', unapplied_paise = 10`},
	} {
		err := ownerErr(ctx, t, db, `UPDATE purchase.debit_notes SET `+c.set+` WHERE id = $1`, note)
		want := "purchase_debit_notes_unapplied_check"
		if c.name == "unapplied above the amount" {
			want = "purchase_debit_notes_unapplied_range_check"
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %s", c.name, err, want)
		}
	}
}

func TestPurchaseCreditApplicationsMigration_DownRefusesWithRows(t *testing.T) {
	t.Parallel()
	ctx, db, dir := openingMigrationDB(t, creditApplicationsKept)
	f := newCreditFixture(ctx, t, db)
	app := uuid.NewString()
	ownerRow(ctx, t, db, `INSERT INTO purchase.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id,
		amount_paise, applied_on, created_at, created_by_membership_id)
		VALUES ($1, $2, $3, 'payment', $4, 'bill', $5, 100, '2026-12-14', now(), $6)`, app, f.tenant, f.supplier, uuid.NewString(), uuid.NewString(), uuid.NewString())

	err := goose.DownToContext(ctx, db, dir, beforeCreditApplications)
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE P0001") {
		t.Fatalf("down while an application exists: %v, want the guard's refusal", err)
	}
	// the guard refused before anything moved: the Down runs once the table is empty
	exec(ctx, t, db, `DELETE FROM purchase.credit_applications`)

	// a cancelled payment alone refuses it too: dropping its columns would count its money again
	f.payment(ctx, t, db, 5000, 5000, true)
	err = goose.DownToContext(ctx, db, dir, beforeCreditApplications)
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE P0001") {
		t.Fatalf("down while a cancelled payment exists: %v, want the guard's refusal", err)
	}
	exec(ctx, t, db, `DELETE FROM purchase.supplier_payments`)
	if err := goose.DownToContext(ctx, db, dir, beforeCreditApplications); err != nil {
		t.Fatalf("down once empty: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, creditApplicationsKept); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
