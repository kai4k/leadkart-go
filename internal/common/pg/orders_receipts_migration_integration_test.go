//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against a database of its own on the permanent test server.
// arch-test:raw-sql-reason — goose schema-migration test: raw inserts are the only way to put rows under the
// constraints, the guards and the privileges under test, and the plan gate reads the shipped body of
// orders.customer_credit_to_apply_paise from the catalogue to plan it.
package pg_test

import (
	"context"
	"database/sql"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

const (
	ordersReceiptsKept   = 20261217010002
	beforeOrdersReceipts = 20261215000003
)

// receiptsDB is a migrated database with the application role, as production runs it: the role is created before
// the migrations so the grants and the _kept revokes reach it.
func receiptsDB(t *testing.T) (context.Context, *sql.DB, *pgx.Conn) {
	t.Helper()
	dsn := emptyDatabase(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	applyMigrations(t, dsn)
	// insertReceipt also seeds the schema of ordersReceiptsKept, which has no party columns yet.
	exec(t.Context(), t, db, `ALTER TABLE orders.receipts ALTER seller SET DEFAULT '{}', ALTER buyer SET DEFAULT '{}'`)
	return t.Context(), db, appRoleConn(t, dsn)
}

// receiptSeq numbers the receipts the tests write: (tenant_id, number_seq) is unique.
var receiptSeq atomic.Int64

// receiptRow is one receipt's values a test varies; the rest are fixed and valid.
type receiptRow struct {
	tenant, customer            string
	amount, onAccount, refunded int64
	order, from                 any // uuid text, or nil
	earmark, reason, reference  string
	method                      string
}

const insertReceipt = `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, reference, received_on,
	on_account_paise, refunded_paise, order_id, from_order_id, earmark, earmark_reason, created_at, created_by_membership_id)
	VALUES ($1, $2, $3, $4, $5, $6, $7, '2026-12-14', $8, $9, $10, $11, $12, $13, now(), $14)`

func (r receiptRow) args(id string) []any {
	earmark, method := r.earmark, r.method
	if earmark == "" {
		earmark = "none"
	}
	if method == "" {
		method = "neft"
	}
	return []any{id, r.tenant, receiptSeq.Add(1), r.customer, r.amount, method, r.reference, r.onAccount, r.refunded, r.order, r.from,
		earmark, r.reason, uuid.NewString()}
}

// add writes the receipt as the owner (foreign keys skipped: the order it names is not the point) and returns its id.
func (r receiptRow) add(ctx context.Context, t *testing.T, db *sql.DB) string {
	t.Helper()
	id := uuid.NewString()
	ownerRow(ctx, t, db, insertReceipt, r.args(id)...)
	return id
}

// insertErr writes the receipt as the owner with the foreign keys skipped and answers the outcome: nil when accepted.
func (r receiptRow) insertErr(ctx context.Context, t *testing.T, db *sql.DB) error {
	t.Helper()
	return ownerErr(ctx, t, db, insertReceipt, r.args(uuid.NewString())...)
}

// requireRefused fails unless err is the SQLSTATE want naming constraint (quoted, as Postgres names it: a name that
// is the tail of another never matches it).
func requireRefused(t *testing.T, what string, err error, want, constraint string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: accepted, want SQLSTATE %s naming %s", what, want, constraint)
		return
	}
	if got := stateOf(t, err); got != want || !strings.Contains(err.Error(), `"`+constraint+`"`) {
		t.Errorf("%s: SQLSTATE %s (%v), want %s naming %s", what, got, err, want, constraint)
	}
}

// A receipt's stored settlement holds its arithmetic: what is on account and what is refunded never exceed the
// amount; an earmark names an order and an order is named only by an earmark; a pending or held earmark keeps the
// whole amount; a released one says why, and only it; an order transfer names the order it came from and is never a
// token; a cancelled receipt is whole, unrefunded, and carries a reason and exactly one author (a member, or the
// operator's person: ADR 0080). A non-empty reference is the company's once, while live (a cancelled receipt frees it), except a transfer's (the source order's
// number may repeat). The application role may insert and update a receipt, never delete one (ADR 0071). The number
// series takes `receipt` and `refund`, and no unknown kind.
func TestOrdersReceiptsMigration_ReceiptChecks(t *testing.T) {
	t.Parallel()
	ctx, db, conn := receiptsDB(t)
	tenant, customer, order := uuid.NewString(), uuid.NewString(), uuid.NewString()
	base := receiptRow{tenant: tenant, customer: customer, amount: 8000, onAccount: 8000}
	with := func(edit func(*receiptRow)) receiptRow {
		r := base
		edit(&r)
		return r
	}

	for _, c := range []struct {
		name, want, constraint string
		row                    receiptRow
	}{
		{"held with less than the whole on account", "23514", "orders_receipts_earmarked_whole_check",
			with(func(r *receiptRow) { r.order, r.earmark, r.onAccount = order, "held", 3000 })},
		{"pending with less than the whole on account", "23514", "orders_receipts_earmarked_whole_check",
			with(func(r *receiptRow) { r.order, r.earmark, r.onAccount = order, "pending", 3000 })},
		{"an order without an earmark", "23514", "orders_receipts_earmark_order_check", with(func(r *receiptRow) { r.order = order })},
		{"an earmark without an order", "23514", "orders_receipts_earmark_order_check", with(func(r *receiptRow) { r.earmark = "applied" })},
		{"released without a reason", "23514", "orders_receipts_earmark_reason_check",
			with(func(r *receiptRow) { r.order, r.earmark = order, "released" })},
		{"a reason on a held receipt", "23514", "orders_receipts_earmark_reason_check",
			with(func(r *receiptRow) { r.order, r.earmark, r.reason = order, "held", "order_cancelled" })},
		{"a reason outside the list", "23514", "receipts_earmark_reason_check",
			with(func(r *receiptRow) { r.order, r.earmark, r.reason = order, "released", "changed_mind" })},
		{"more on account than the amount", "23514", "orders_receipts_on_account_check", with(func(r *receiptRow) { r.onAccount = 8001 })},
		{"less than nothing on account", "23514", "orders_receipts_on_account_check", with(func(r *receiptRow) { r.onAccount = -1 })},
		{"on account and refunded above the amount", "23514", "orders_receipts_on_account_check",
			with(func(r *receiptRow) { r.onAccount, r.refunded = 5000, 4000 })},
		{"less than nothing refunded", "23514", "orders_receipts_on_account_check", with(func(r *receiptRow) { r.onAccount, r.refunded = 0, -1 })},
		{"a cheque (it goes to the register)", "23514", "receipts_method_check", with(func(r *receiptRow) { r.method = "cheque" })},
		{"an earmark outside the list", "23514", "receipts_earmark_check", with(func(r *receiptRow) { r.order, r.earmark = order, "lifted" })},
		{"an order transfer from no order", "23514", "orders_receipts_transfer_check", with(func(r *receiptRow) { r.method = "order_transfer" })},
		{"a upi receipt from an order", "23514", "orders_receipts_transfer_check", with(func(r *receiptRow) { r.method, r.from = "upi", order })},
		{"an order transfer as a token", "23514", "orders_receipts_transfer_check",
			with(func(r *receiptRow) {
				r.method, r.from, r.order, r.earmark = "order_transfer", uuid.NewString(), order, "pending"
			})},
	} {
		requireRefused(t, c.name, c.row.insertErr(ctx, t, db), c.want, c.constraint)
	}
	for _, accepted := range []receiptRow{
		with(func(r *receiptRow) { r.order, r.earmark = order, "pending" }),
		with(func(r *receiptRow) { r.order, r.earmark = order, "held" }),
		with(func(r *receiptRow) { r.order, r.earmark, r.onAccount = order, "applied", 0 }),
		with(func(r *receiptRow) { r.order, r.earmark, r.reason = order, "released", "order_cancelled" }),
		with(func(r *receiptRow) { r.order, r.earmark, r.reason = order, "released", "token_already_recorded" }),
		with(func(r *receiptRow) { r.order, r.earmark, r.reason = order, "released", "order_not_awaiting_token" }),
		with(func(r *receiptRow) { r.order, r.earmark, r.reason = order, "released", "receipt_cancelled" }),
		with(func(r *receiptRow) { r.onAccount = 0 }),
		with(func(r *receiptRow) { r.onAccount, r.refunded = 5000, 3000 }),
		with(func(r *receiptRow) { r.method, r.from = "order_transfer", order }),
	} {
		if err := accepted.insertErr(ctx, t, db); err != nil {
			t.Errorf("%+v: %v, want accepted", accepted, err)
		}
	}

	// a reference is the company's once when not empty; empty ones never clash; another company's is its own; a
	// transfer's repeats (it is the source order's number)
	ref := with(func(r *receiptRow) { r.reference = "UTR-1" })
	ref.add(ctx, t, db)
	requireRefused(t, "a reference the company used", ref.insertErr(ctx, t, db), "23505", "uq_orders_receipts_reference")
	// a cancelled receipt frees its reference: record it again once the first is cancelled; while one is live, a repeat clashes
	const cancelRef = `UPDATE orders.receipts SET cancelled_at = now(), cancel_reason = 'keyed twice', cancelled_by_membership_id = gen_random_uuid() WHERE id = $1`
	freed := with(func(r *receiptRow) { r.reference = "UTR-FREED" })
	freedID := freed.add(ctx, t, db)
	requireRefused(t, "a live reference again", freed.insertErr(ctx, t, db), "23505", "uq_orders_receipts_reference")
	if _, err := db.ExecContext(ctx, cancelRef, freedID); err != nil {
		t.Fatalf("cancel the receipt: %v", err)
	}
	if err := freed.insertErr(ctx, t, db); err != nil {
		t.Errorf("a reference its cancelled receipt freed: %v, want accepted", err)
	}
	freed.add(ctx, t, db)
	requireRefused(t, "the freed reference while live again", freed.insertErr(ctx, t, db), "23505", "uq_orders_receipts_reference")
	upi := with(func(r *receiptRow) { r.method, r.reference = "upi", "UPI-9" })
	upi.add(ctx, t, db)
	requireRefused(t, "a upi reference the company used", upi.insertErr(ctx, t, db), "23505", "uq_orders_receipts_reference")
	transfer := with(func(r *receiptRow) { r.method, r.from, r.reference = "order_transfer", order, "SO-0007" })
	transfer.add(ctx, t, db)
	if err := transfer.insertErr(ctx, t, db); err != nil {
		t.Errorf("two order transfers with one reference: %v, want accepted", err)
	}
	base.add(ctx, t, db)
	base.add(ctx, t, db)
	with(func(r *receiptRow) { r.tenant, r.reference = uuid.NewString(), "UTR-1" }).add(ctx, t, db)
	numbered := base.args(uuid.NewString())
	ownerRow(ctx, t, db, insertReceipt, numbered...)
	again := base.args(uuid.NewString())
	again[2] = numbered[2]
	requireRefused(t, "a number the company used", ownerErr(ctx, t, db, insertReceipt, again...), "23505", "uq_orders_receipts_number")

	// the number series: a receipt's and a refund's are kept; an unknown kind is refused
	for _, kind := range []string{"receipt", "refund"} {
		if err := ownerErr(ctx, t, db, `INSERT INTO orders.document_number_sequences (tenant_id, kind, last_used) VALUES ($1, $2, 1)`, tenant, kind); err != nil {
			t.Errorf("a %s sequence: %v, want accepted", kind, err)
		}
	}
	requireRefused(t, "an unknown sequence kind", ownerErr(ctx, t, db, `INSERT INTO orders.document_number_sequences (tenant_id, kind) VALUES ($1, 'bogus')`, tenant),
		"23514", "document_number_sequences_kind_check")

	// cancellation: a reason and exactly one author once cancelled, neither while it stands; whole and unrefunded
	whole := base.add(ctx, t, db)
	for _, c := range []struct{ name, set string }{
		{"cancelled with no author or reason", `cancelled_at = now()`},
		{"cancelled with no author", `cancelled_at = now(), cancel_reason = 'x'`},
		{"cancelled with no reason", `cancelled_at = now(), cancelled_by_membership_id = gen_random_uuid()`},
		{"cancelled by both a member and the operator person", `cancelled_at = now(), cancel_reason = 'x',
			cancelled_by_membership_id = gen_random_uuid(), cancelled_by_operator_person_id = gen_random_uuid()`},
		{"an author on a receipt that stands", `cancelled_by_membership_id = gen_random_uuid()`},
		{"a reason on a receipt that stands", `cancel_reason = 'x'`},
	} {
		_, err := db.ExecContext(ctx, `UPDATE orders.receipts SET `+c.set+` WHERE id = $1`, whole)
		requireRefused(t, c.name, err, "23514", "orders_receipts_cancelled_check")
	}
	const cancel = `UPDATE orders.receipts SET cancelled_at = now(), cancel_reason = 'x', cancelled_by_membership_id = gen_random_uuid() WHERE id = $1`
	part := with(func(r *receiptRow) { r.onAccount = 3000 }).add(ctx, t, db)
	_, err := db.ExecContext(ctx, cancel, part)
	requireRefused(t, "cancelled while part applied", err, "23514", "orders_receipts_cancelled_whole_check")
	refunded := with(func(r *receiptRow) { r.onAccount, r.refunded = 7999, 1 }).add(ctx, t, db)
	_, err = db.ExecContext(ctx, cancel, refunded)
	requireRefused(t, "cancelled while part refunded", err, "23514", "orders_receipts_cancelled_whole_check")
	if _, err := db.ExecContext(ctx, `UPDATE orders.receipts SET cancelled_at = now(), cancel_reason = 'keyed twice',
		cancelled_by_operator_person_id = gen_random_uuid() WHERE id = $1`, whole); err != nil {
		t.Errorf("cancelled by the operator person: %v", err)
	}
	// a cancelled receipt keeps no order waiting: never pending or held; a released one is cancelled as any other
	for _, earmark := range []string{"pending", "held"} {
		kept := with(func(r *receiptRow) { r.order, r.earmark = order, earmark }).add(ctx, t, db)
		_, err := db.ExecContext(ctx, cancel, kept)
		requireRefused(t, "cancelled while "+earmark, err, "23514", "orders_receipts_cancelled_earmark_check")
	}
	released := with(func(r *receiptRow) { r.order, r.earmark, r.reason = order, "released", "receipt_cancelled" }).add(ctx, t, db)
	if _, err := db.ExecContext(ctx, cancel, released); err != nil {
		t.Errorf("cancelled once released: %v, want accepted", err)
	}

	// the application role: inserts and updates a receipt, never deletes one; the order it names exists
	stands := base.add(ctx, t, db)
	for _, c := range []struct{ name, want, constraint, q string }{
		{"UPDATE as the role", "", "", `UPDATE orders.receipts SET on_account_paise = 0, version = version + 1 WHERE id = $1`},
		{"DELETE as the role", "42501", "", `DELETE FROM orders.receipts WHERE id = $1`},
	} {
		got, msg := appStatementState(ctx, t, conn, tenant, c.q, stands)
		if got != c.want {
			t.Errorf("%s: SQLSTATE %q (%s), want %q", c.name, got, msg, c.want)
		}
	}
	if got, msg := appStatementState(ctx, t, conn, tenant, insertReceipt, base.args(uuid.NewString())...); got != "" {
		t.Errorf("INSERT as the role: SQLSTATE %s (%s)", got, msg)
	}
	got, msg := appStatementState(ctx, t, conn, tenant, insertReceipt, with(func(r *receiptRow) { r.order, r.earmark = order, "held" }).args(uuid.NewString())...)
	if got != "23503" || !strings.Contains(msg, "fk_orders_receipts_order") {
		t.Errorf("an earmark naming no order: SQLSTATE %q (%s), want 23503 fk_orders_receipts_order", got, msg)
	}
	got, msg = appStatementState(ctx, t, conn, tenant, insertReceipt, with(func(r *receiptRow) { r.method, r.from = "order_transfer", order }).args(uuid.NewString())...)
	if got != "23503" || !strings.Contains(msg, "fk_orders_receipts_from_order") {
		t.Errorf("a transfer from no order: SQLSTATE %q (%s), want 23503 fk_orders_receipts_from_order", got, msg)
	}
}

const insertOrdersApplication = `INSERT INTO orders.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id,
	amount_paise, reverses_id, reason, applied_on, created_at, created_by_membership_id, operator_person_id)
	VALUES ($1, $2, $3, $4, $5, $6, $7, 100, $8, $9, '2026-12-14', now(), $10, $11)`

// An application of customer credit is append-only, as plan 1's purchase.credit_applications: the role inserts and
// reads, never updates or deletes; an application is reversed once, by a row with a reason; one author; the orders
// kinds only (a receipt, an opening or an invoice as the source; an invoice or an opening as the target).
func TestOrdersCreditApplicationsMigration_AppendOnly(t *testing.T) {
	t.Parallel()
	ctx, _, conn := receiptsDB(t)
	tenant, party := uuid.NewString(), uuid.NewString()
	first, src, tgt, by, self := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	row := func(id, sourceKind, source, targetKind, target string, reverses any, reason string, member, operator any) []any {
		return []any{id, tenant, party, sourceKind, source, targetKind, target, reverses, reason, member, operator}
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, insertOrdersApplication, row(first, "receipt", src, "invoice", tgt, nil, "", by, nil)...); err != nil {
		t.Fatalf("insert an application as the app role: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	insert := func(args ...any) func() (string, string) {
		return func() (string, string) {
			return appStatementState(ctx, t, conn, tenant, insertOrdersApplication, args...)
		}
	}
	for _, c := range []struct {
		name, want, constraint string
		got                    func() (string, string)
	}{
		{"UPDATE is refused to the role", "42501", "", func() (string, string) {
			return appStatementState(ctx, t, conn, tenant, `UPDATE orders.credit_applications SET amount_paise = 1 WHERE id = $1`, first)
		}},
		{"DELETE is refused to the role", "42501", "", func() (string, string) {
			return appStatementState(ctx, t, conn, tenant, `DELETE FROM orders.credit_applications WHERE id = $1`, first)
		}},
		{"an opening source on an opening target", "", "", insert(row(uuid.NewString(), "opening", src, "opening", tgt, nil, "", nil, uuid.NewString())...)},
		{"an invoice source", "", "", insert(row(uuid.NewString(), "invoice", src, "invoice", tgt, nil, "", by, nil)...)},
		{"a reversal with a reason", "", "", insert(row(uuid.NewString(), "receipt", src, "invoice", tgt, first, "keyed twice", by, nil)...)},
		{"a second reversal of one application", "23505", "uq_orders_credit_applications_reverses", func() (string, string) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, insertOrdersApplication, row(uuid.NewString(), "receipt", src, "invoice", tgt, first, "one", by, nil)...); err != nil {
				t.Fatalf("first reversal: %v", err)
			}
			_, err = tx.Exec(ctx, insertOrdersApplication, row(uuid.NewString(), "receipt", src, "invoice", tgt, first, "two", by, nil)...)
			if err == nil {
				return "", "the second reversal was accepted"
			}
			return stateOf(t, err), err.Error()
		}},
		{"a reversal without a reason", "23514", "orders_credit_applications_reversal_reason_check", insert(row(uuid.NewString(), "receipt", src, "invoice", tgt, first, "", by, nil)...)},
		{"a reason without a reversal", "23514", "orders_credit_applications_reversal_reason_check", insert(row(uuid.NewString(), "receipt", src, "invoice", tgt, nil, "why", by, nil)...)},
		{"a reversal of nothing", "23503", "fk_orders_credit_applications_reverses", insert(row(uuid.NewString(), "receipt", src, "invoice", tgt, uuid.NewString(), "r", by, nil)...)},
		{"a row that reverses itself", "23514", "orders_credit_applications_not_self_check", insert(row(self, "receipt", src, "invoice", tgt, self, "r", by, nil)...)},
		{"both authors", "23514", "orders_credit_applications_author_check", insert(row(uuid.NewString(), "receipt", src, "invoice", tgt, nil, "", by, uuid.NewString())...)},
		{"no author", "23514", "orders_credit_applications_author_check", insert(row(uuid.NewString(), "receipt", src, "invoice", tgt, nil, "", nil, nil)...)},
		{"a source applied to itself", "23514", "orders_credit_applications_distinct_check", insert(row(uuid.NewString(), "invoice", src, "invoice", src, nil, "", by, nil)...)},
		{"a purchase source kind", "23514", "credit_applications_source_kind_check", insert(row(uuid.NewString(), "payment", src, "invoice", tgt, nil, "", by, nil)...)},
		{"a purchase target kind", "23514", "credit_applications_target_kind_check", insert(row(uuid.NewString(), "receipt", src, "bill", tgt, nil, "", by, nil)...)},
		{"a receipt is never a target", "23514", "credit_applications_target_kind_check", insert(row(uuid.NewString(), "invoice", src, "receipt", tgt, nil, "", by, nil)...)},
	} {
		got, msg := c.got()
		if got != c.want || !strings.Contains(msg, c.constraint) {
			t.Errorf("%s: SQLSTATE %q (%s), want %q naming %q", c.name, got, msg, c.want, c.constraint)
		}
	}
}

const insertAdvanceRefund = `INSERT INTO orders.advance_refunds (id, tenant_id, number_seq, customer_lead_id, receipt_id, amount_paise, method,
	paid_on, reverses_id, reason, created_at, created_by_membership_id, operator_person_id)
	VALUES ($1, $2, $3, $4, $5, 100, $6, '2026-12-14', $7, $8, now(), $9, $10)`

// An advance refund (money on account paid back) is append-only: the role inserts and reads, never updates or
// deletes. A refund is numbered (RFD) and carries no reason; its reversal is not numbered, names the refund and says
// why, and a refund is reversed once. One author; any method a refund is paid by (a cheque too, never an order
// transfer); the receipt it pays back exists.
func TestOrdersAdvanceRefundsMigration_AppendOnly(t *testing.T) {
	t.Parallel()
	ctx, db, conn := receiptsDB(t)
	tenant, customer, receipt, by := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	row := func(id string, number any, method string, reverses any, reason string, member, operator any) []any {
		return []any{id, tenant, number, customer, receipt, method, reverses, reason, member, operator}
	}
	refund, self := uuid.NewString(), uuid.NewString()
	ownerRow(ctx, t, db, insertAdvanceRefund, row(refund, 1, "neft", nil, "", by, nil)...)
	ownerRow(ctx, t, db, insertAdvanceRefund, row(uuid.NewString(), 2, "cheque", nil, "", nil, uuid.NewString())...)
	ownerRow(ctx, t, db, insertAdvanceRefund, row(uuid.NewString(), nil, "neft", refund, "paid twice", by, nil)...)

	for _, c := range []struct {
		name, want, constraint string
		args                   []any
	}{
		{"a number the company used", "23505", "uq_orders_advance_refunds_number", row(uuid.NewString(), 1, "neft", nil, "", by, nil)},
		{"a second reversal of one refund", "23505", "uq_orders_advance_refunds_reverses", row(uuid.NewString(), nil, "neft", refund, "again", by, nil)},
		{"a reversal with a number", "23514", "orders_advance_refunds_reversal_check", row(uuid.NewString(), 3, "neft", uuid.NewString(), "r", by, nil)},
		{"a reversal without a reason", "23514", "orders_advance_refunds_reversal_check", row(uuid.NewString(), nil, "neft", uuid.NewString(), "", by, nil)},
		{"a refund without a number", "23514", "orders_advance_refunds_reversal_check", row(uuid.NewString(), nil, "neft", nil, "", by, nil)},
		{"a reason on a refund", "23514", "orders_advance_refunds_reversal_check", row(uuid.NewString(), 4, "neft", nil, "why", by, nil)},
		{"a row that reverses itself", "23514", "orders_advance_refunds_not_self_check", row(self, nil, "neft", self, "r", by, nil)},
		{"a number of zero", "23514", "orders_advance_refunds_reversal_check", row(uuid.NewString(), 0, "neft", nil, "", by, nil)},
		{"two authors", "23514", "orders_advance_refunds_author_check", row(uuid.NewString(), 5, "neft", nil, "", by, uuid.NewString())},
		{"no author", "23514", "orders_advance_refunds_author_check", row(uuid.NewString(), 6, "neft", nil, "", nil, nil)},
		{"an order transfer", "23514", "advance_refunds_method_check", row(uuid.NewString(), 7, "order_transfer", nil, "", by, nil)},
	} {
		requireRefused(t, c.name, ownerErr(ctx, t, db, insertAdvanceRefund, c.args...), c.want, c.constraint)
	}

	for _, c := range []struct{ name, want, constraint, q string }{
		{"UPDATE as the role", "42501", "", `UPDATE orders.advance_refunds SET reason = 'x' WHERE id = $1`},
		{"DELETE as the role", "42501", "", `DELETE FROM orders.advance_refunds WHERE id = $1`},
	} {
		if got, msg := appStatementState(ctx, t, conn, tenant, c.q, refund); got != c.want {
			t.Errorf("%s: SQLSTATE %q (%s), want %q", c.name, got, msg, c.want)
		}
	}
	got, msg := appStatementState(ctx, t, conn, tenant, insertAdvanceRefund, row(uuid.NewString(), 8, "neft", nil, "", by, nil)...)
	if got != "23503" || !strings.Contains(msg, "fk_orders_advance_refunds_receipt") {
		t.Errorf("a refund of no receipt: SQLSTATE %q (%s), want 23503 fk_orders_advance_refunds_receipt", got, msg)
	}
}

const insertCancelSettlement = `INSERT INTO orders.order_cancel_settlements (tenant_id, order_id, money, kept_paise, refunded_paise, settled_at,
	created_by_membership_id, operator_person_id) VALUES ($1, $2, $3, $4, $5, now(), $6, $7)`

// insertCancelOutcome is a settlement with its outcome and failure reason (by a member).
const insertCancelOutcome = `INSERT INTO orders.order_cancel_settlements (tenant_id, order_id, money, kept_paise, refunded_paise, settled_at,
	created_by_membership_id, outcome, failure_reason) VALUES ($1, $2, $3, $4, $5, now(), $6, $7, $8)`

// An order's cancel settles its money once (ADR 0086 §2): one row per order, append-only for the role; what is kept
// and refunded is never below zero; the choice is none, keep as advance or refund, and it decides which amount may be
// above zero (keep as advance: nothing refunded; refund: nothing kept; none: neither); a failed settlement (F18) says
// why and moves nothing, a settled one gives no reason; one author; the order exists.
func TestOrdersCancelSettlementsMigration_OnePerOrder(t *testing.T) {
	t.Parallel()
	ctx, db, conn := receiptsDB(t)
	tenant, order, by := uuid.NewString(), uuid.NewString(), uuid.NewString()
	ownerRow(ctx, t, db, insertCancelSettlement, tenant, order, "keep_as_advance", 5000, 0, by, nil)
	ownerRow(ctx, t, db, insertCancelSettlement, tenant, uuid.NewString(), "refund", 0, 5000, nil, uuid.NewString())
	ownerRow(ctx, t, db, insertCancelSettlement, tenant, uuid.NewString(), "none", 0, 0, by, nil)
	ownerRow(ctx, t, db, insertCancelSettlement, tenant, uuid.NewString(), "keep_as_advance", 0, 0, by, nil)
	ownerRow(ctx, t, db, insertCancelSettlement, tenant, uuid.NewString(), "refund", 0, 0, by, nil)
	for _, c := range []struct {
		name, want, constraint string
		args                   []any
	}{
		{"a second settlement of one order", "23505", "order_cancel_settlements_pkey", []any{tenant, order, "refund", 0, 5000, by, nil}},
		{"a choice outside the list", "23514", "order_cancel_settlements_money_check", []any{tenant, uuid.NewString(), "split", 0, 0, by, nil}},
		{"less than nothing kept", "23514", "order_cancel_settlements_kept_paise_check", []any{tenant, uuid.NewString(), "keep_as_advance", -1, 0, by, nil}},
		{"less than nothing refunded", "23514", "order_cancel_settlements_refunded_paise_check", []any{tenant, uuid.NewString(), "refund", 0, -1, by, nil}},
		{"two authors", "23514", "orders_order_cancel_settlements_author_check", []any{tenant, uuid.NewString(), "none", 0, 0, by, uuid.NewString()}},
		{"no author", "23514", "orders_order_cancel_settlements_author_check", []any{tenant, uuid.NewString(), "none", 0, 0, nil, nil}},
		{"kept as advance and refunded", "23514", "orders_order_cancel_settlements_amounts_check", []any{tenant, uuid.NewString(), "keep_as_advance", 5000, 1, by, nil}},
		{"refunded and kept", "23514", "orders_order_cancel_settlements_amounts_check", []any{tenant, uuid.NewString(), "refund", 1, 5000, by, nil}},
		{"nothing to settle yet kept", "23514", "orders_order_cancel_settlements_amounts_check", []any{tenant, uuid.NewString(), "none", 1, 0, by, nil}},
		{"nothing to settle yet refunded", "23514", "orders_order_cancel_settlements_amounts_check", []any{tenant, uuid.NewString(), "none", 0, 1, by, nil}},
	} {
		requireRefused(t, c.name, ownerErr(ctx, t, db, insertCancelSettlement, c.args...), c.want, c.constraint)
	}
	// a failed settlement says why and keeps and refunds nothing; a settled one gives no reason
	if err := ownerErr(ctx, t, db, insertCancelOutcome, tenant, uuid.NewString(), "refund", 0, 0, by, "failed", "refund_exceeds_credit"); err != nil {
		t.Errorf("failed with a reason and nothing moved: %v, want accepted", err)
	}
	if err := ownerErr(ctx, t, db, insertCancelOutcome, tenant, uuid.NewString(), "refund", 0, 0, by, "failed", "refund_dated_before_money"); err != nil {
		t.Errorf("failed, refund dated before the money: %v, want accepted", err)
	}
	if err := ownerErr(ctx, t, db, insertCancelOutcome, tenant, uuid.NewString(), "refund", 0, 0, by, "failed", "refund_duplicate_reference"); err != nil {
		t.Errorf("failed, the refund's reference taken by another payment: %v, want accepted", err)
	}
	for _, c := range []struct {
		name, constraint string
		args             []any
	}{
		{"failed without a reason", "orders_order_cancel_settlements_outcome_check", []any{tenant, uuid.NewString(), "refund", 0, 0, by, "failed", ""}},
		{"a reason on a settled row", "orders_order_cancel_settlements_outcome_check", []any{tenant, uuid.NewString(), "refund", 0, 5000, by, "settled", "refund_exceeds_credit"}},
		{"failed with 1 refunded", "orders_order_cancel_settlements_outcome_check", []any{tenant, uuid.NewString(), "refund", 0, 1, by, "failed", "refund_exceeds_credit"}},
		{"an outcome outside the list", "order_cancel_settlements_outcome_check", []any{tenant, uuid.NewString(), "none", 0, 0, by, "pending", ""}},
		{"a failure reason outside the list", "order_cancel_settlements_failure_reason_check", []any{tenant, uuid.NewString(), "none", 0, 0, by, "failed", "bank_down"}},
	} {
		requireRefused(t, c.name, ownerErr(ctx, t, db, insertCancelOutcome, c.args...), "23514", c.constraint)
	}
	for _, c := range []struct{ name, want, q string }{
		{"UPDATE as the role", "42501", `UPDATE orders.order_cancel_settlements SET kept_paise = 0 WHERE order_id = $1`},
		{"DELETE as the role", "42501", `DELETE FROM orders.order_cancel_settlements WHERE order_id = $1`},
	} {
		if got, msg := appStatementState(ctx, t, conn, tenant, c.q, order); got != c.want {
			t.Errorf("%s: SQLSTATE %q (%s), want %q", c.name, got, msg, c.want)
		}
	}
	got, msg := appStatementState(ctx, t, conn, tenant, insertCancelSettlement, tenant, uuid.NewString(), "none", 0, 0, by, nil)
	if got != "23503" || !strings.Contains(msg, "fk_orders_order_cancel_settlements_order") {
		t.Errorf("a settlement of no order: SQLSTATE %q (%s), want 23503 fk_orders_order_cancel_settlements_order", got, msg)
	}
}

// insertReceivable is one invoice's (or, with $5 NULL and $6 set, one opening's) receivable row, as the owner.
const insertReceivable = `INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, opening_receivable_id, customer_lead_id, invoice_number,
	issued_at, due_on, billed_paise, received_paise, credited_paise, applied_in_paise, applied_out_paise, outstanding_paise, created_by_membership_id)
	VALUES ($1, $2, $3, $4, $5, 'INV-1', now(), '2026-12-31', $6, $7, 0, $8, $9, $10, gen_random_uuid())`

// receivableRow is one receivables row: an invoice's unless opening, with its figures.
type receivableRow struct {
	tenant, customer                                     string
	opening                                              bool
	billed, received, appliedIn, appliedOut, outstanding int64
}

func (r receivableRow) args() []any {
	var invoice, order, opening any = uuid.NewString(), uuid.NewString(), nil
	if r.opening {
		invoice, order, opening = nil, nil, uuid.NewString()
	}
	return []any{r.tenant, invoice, order, opening, r.customer, r.billed, r.received, r.appliedIn, r.appliedOut, r.outstanding}
}

// The receivables projection adds up with the applications: outstanding = billed - received - credited - written off
// + charges - applied in (credit set against the document) + applied out (the document's own credit used).
func TestOrdersReceivablesMigration_AddsUpWithApplications(t *testing.T) {
	t.Parallel()
	ctx, db, _ := openingMigrationDB(t, ordersReceiptsKept)
	tenant, customer := uuid.NewString(), uuid.NewString()
	for _, c := range []struct {
		name, constraint string
		row              receivableRow
	}{
		{"an invoice of 10000 with 4000 applied, 6000 owed", "", receivableRow{billed: 10000, appliedIn: 4000, outstanding: 6000}},
		{"an opening credit of 5000 with 2000 used, 3000 left", "", receivableRow{opening: true, billed: -5000, appliedOut: 2000, outstanding: -3000}},
		{"an overpaid invoice with its excess used", "", receivableRow{billed: 10000, received: 10700, appliedOut: 700, outstanding: 0}},
		{"an invoice with 4000 applied still owing 10000", "orders_receivables_adds_up_check", receivableRow{billed: 10000, appliedIn: 4000, outstanding: 10000}},
		{"an opening credit used without its outstanding", "orders_receivables_adds_up_check", receivableRow{opening: true, billed: -5000, appliedOut: 2000, outstanding: -5000}},
		{"a negative application in", "orders_receivables_applied_in_check", receivableRow{billed: 10000, appliedIn: -1, outstanding: 10001}},
		{"a negative application out", "orders_receivables_applied_out_check", receivableRow{billed: 10000, appliedOut: -1, outstanding: 9999}},
	} {
		c.row.tenant, c.row.customer = tenant, customer
		err := ownerErr(ctx, t, db, insertReceivable, c.row.args()...)
		if c.constraint == "" {
			if err != nil {
				t.Errorf("%s: %v, want accepted", c.name, err)
			}
			continue
		}
		requireRefused(t, c.name, err, "23514", c.constraint)
	}
}

// A payment pays an order and nothing else: the payments of the opening receivables retire (spec "Retired"; money for
// an opening bill is a receipt applied to it), so orders.payments.opening_receivable_id and its index are gone and an
// order is required.
func TestOrdersPaymentsMigration_PaysAnOrderOnly(t *testing.T) {
	t.Parallel()
	ctx, db, _ := openingMigrationDB(t, ordersReceiptsKept)
	err := ownerErr(ctx, t, db, `INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id)
		VALUES (gen_random_uuid(), gen_random_uuid(), NULL, 'refund', 'neft', 100, now(), now(), gen_random_uuid())`)
	requireRefused(t, "a payment of no order", err, "23502", "order_id")
	_, err = db.ExecContext(ctx, `SELECT opening_receivable_id FROM orders.payments`)
	requireRefused(t, "the opening receivable column", err, "42703", "opening_receivable_id")
	var indexes int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = 'orders' AND indexname = 'idx_orders_payments_tenant_opening_received'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 0 {
		t.Errorf("idx_orders_payments_tenant_opening_received still exists")
	}
}

const insertTransferPayment = `INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at,
	recorded_by_membership_id, cheque_id, external_reference) VALUES (gen_random_uuid(), $5, gen_random_uuid(), $1, $2, 100, now(), now(),
	gen_random_uuid(), $3, $4)`

// An order's money moved to another order (ruling Q3) leaves it as a transfer_out payment by order_transfer, and only
// such a payment is an order transfer; a cheque never carries one. A transfer carries no external reference, so the
// company's unique reference index never sees one.
func TestOrdersPaymentsMigration_TransferOut(t *testing.T) {
	t.Parallel()
	ctx, db, _ := openingMigrationDB(t, ordersReceiptsKept)
	tenant := uuid.NewString()
	// one transfer stands; a second of the same company, also without a reference, stands beside it
	ownerRow(ctx, t, db, insertTransferPayment, "transfer_out", "order_transfer", nil, "", tenant)
	for _, c := range []struct {
		name                            string
		kind, method, cheque, reference any
	}{
		{"a second transfer out, also without a reference", "transfer_out", "order_transfer", nil, ""},
		{"a full payment with its reference", "full", "neft", nil, "UTR-1"},
	} {
		if err := ownerErr(ctx, t, db, insertTransferPayment, c.kind, c.method, c.cheque, c.reference, tenant); err != nil {
			t.Errorf("%s: %v, want accepted", c.name, err)
		}
	}
	for _, c := range []struct {
		name, constraint                string
		kind, method, cheque, reference any
	}{
		{"a transfer out by upi", "orders_payments_transfer_check", "transfer_out", "upi", nil, ""},
		{"a full payment by order transfer", "orders_payments_transfer_check", "full", "order_transfer", nil, ""},
		{"a transfer out on a cheque", "orders_payments_transfer_check", "transfer_out", "order_transfer", uuid.NewString(), ""},
		{"a transfer out with a reference", "orders_payments_transfer_reference_check", "transfer_out", "order_transfer", nil, "SO-0007"},
		{"a kind outside the list", "payments_kind_check", "transfer_in", "neft", nil, ""},
	} {
		requireRefused(t, c.name, ownerErr(ctx, t, db, insertTransferPayment, c.kind, c.method, c.cheque, c.reference, tenant), "23514", c.constraint)
	}
}

// Pre-launch, a database is recreated, never backfilled: the Up refuses while a payment names an opening receivable,
// and changes nothing; once none does, it runs.
func TestOrdersReceiptsMigration_UpRefusesPaymentsOnOpenings(t *testing.T) {
	t.Parallel()
	ctx, db, dir := openingMigrationDB(t, beforeOrdersReceipts)
	ownerRow(ctx, t, db, `INSERT INTO orders.payments (id, tenant_id, order_id, opening_receivable_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id)
		VALUES (gen_random_uuid(), gen_random_uuid(), NULL, gen_random_uuid(), 'full', 'neft', 100, now(), now(), gen_random_uuid())`)
	err := goose.UpToContext(ctx, db, dir, ordersReceiptsKept)
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE P0001") {
		t.Fatalf("up while a payment names an opening: %v, want the guard's refusal", err)
	}
	var receipts int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname = 'orders' AND tablename = 'receipts'`).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if receipts != 0 {
		t.Fatalf("the refused Up left orders.receipts behind")
	}
	exec(ctx, t, db, `DELETE FROM orders.payments`)
	if err := goose.UpToContext(ctx, db, dir, ordersReceiptsKept); err != nil {
		t.Fatalf("up once no payment names an opening: %v", err)
	}
}

// A rollback never destroys business records (ADR 0071): the Down refuses while a receipt, an application, an advance
// refund or a cancel settlement exists, and runs on an empty schema, which then migrates up again.
func TestOrdersReceiptsMigration_DownRefusesWithRows(t *testing.T) {
	t.Parallel()
	ctx, db, dir := openingMigrationDB(t, ordersReceiptsKept)
	tenant, by := uuid.NewString(), uuid.NewString()
	for _, c := range []struct {
		table string
		add   func()
	}{
		{"orders.receipts", func() {
			receiptRow{tenant: tenant, customer: uuid.NewString(), amount: 100, onAccount: 100}.add(ctx, t, db)
		}},
		{"orders.credit_applications", func() {
			ownerRow(ctx, t, db, insertOrdersApplication, uuid.NewString(), tenant, uuid.NewString(), "opening", uuid.NewString(), "invoice",
				uuid.NewString(), nil, "", by, nil)
		}},
		{"orders.advance_refunds", func() {
			ownerRow(ctx, t, db, insertAdvanceRefund, uuid.NewString(), tenant, 1, uuid.NewString(), uuid.NewString(), "neft", nil, "", by, nil)
		}},
		{"orders.order_cancel_settlements", func() {
			ownerRow(ctx, t, db, insertCancelSettlement, tenant, uuid.NewString(), "none", 0, 0, by, nil)
		}},
	} {
		c.add()
		err := goose.DownToContext(ctx, db, dir, beforeOrdersReceipts)
		if err == nil || !strings.Contains(err.Error(), "SQLSTATE P0001") {
			t.Fatalf("down while a row of %s exists: %v, want the guard's refusal", c.table, err)
		}
		exec(ctx, t, db, `DELETE FROM `+c.table)
	}
	if err := goose.DownToContext(ctx, db, dir, beforeOrdersReceipts); err != nil {
		t.Fatalf("down once empty: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, ordersReceiptsKept); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// A customer's credit to apply is its receipts' money on account (not cancelled, not pending or held for an order; a
// released earmark's money is the customer's again) and the credit of its receivables below zero (an opening credit,
// an overpaid invoice); another customer's, or another company's, never counts.
func TestOrdersCreditToApply_SumsReceiptsAndCredits(t *testing.T) {
	t.Parallel()
	ctx, db, _ := openingMigrationDB(t, ordersReceiptsKept)
	tenant, customer, order := uuid.NewString(), uuid.NewString(), uuid.NewString()
	mine := receiptRow{tenant: tenant, customer: customer}
	r := mine
	r.amount, r.onAccount = 8000, 3000
	r.add(ctx, t, db) // 3000 on account
	r = mine
	r.amount, r.onAccount, r.order, r.earmark = 4000, 4000, order, "pending"
	r.add(ctx, t, db) // a token awaiting its order: not credit to apply
	r = mine
	r.amount, r.onAccount, r.order, r.earmark = 5000, 5000, order, "held"
	r.add(ctx, t, db) // held for its order: not credit to apply
	r = mine
	r.amount, r.onAccount, r.order, r.earmark, r.reason = 1000, 1000, order, "released", "order_cancelled"
	r.add(ctx, t, db) // released by the order's cancel: 1000 on account
	r = mine
	r.amount, r.onAccount = 4000, 4000
	cancelled := r.add(ctx, t, db)
	exec(ctx, t, db, `UPDATE orders.receipts SET cancelled_at = now(), cancel_reason = 'wrong customer', cancelled_by_membership_id = gen_random_uuid() WHERE id = $1`, cancelled)
	r = mine
	r.amount, r.onAccount, r.order, r.earmark = 2500, 0, uuid.NewString(), "applied"
	r.add(ctx, t, db) // applied to its order's invoice whole
	receiptRow{tenant: tenant, customer: uuid.NewString(), amount: 100, onAccount: 100}.add(ctx, t, db)
	receiptRow{tenant: uuid.NewString(), customer: customer, amount: 100, onAccount: 100}.add(ctx, t, db)

	for _, row := range []receivableRow{
		{opening: true, billed: -2000, outstanding: -2000},  // an opening credit
		{billed: 10000, received: 10700, outstanding: -700}, // an overpaid invoice
		{billed: 9000, outstanding: 9000},                   // owed: not credit
		{opening: true, billed: -300, appliedOut: 300},      // an opening credit used up
	} {
		row.tenant, row.customer = tenant, customer
		ownerRow(ctx, t, db, insertReceivable, row.args()...)
	}
	ownerRow(ctx, t, db, insertReceivable, receivableRow{tenant: tenant, customer: uuid.NewString(), opening: true, billed: -50, outstanding: -50}.args()...)

	var got int64
	if err := db.QueryRowContext(ctx, `SELECT orders.customer_credit_to_apply_paise($1, $2)`, tenant, customer).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != 6700 {
		t.Errorf("customer_credit_to_apply_paise = %d, want 6700 (3000 on account + 1000 released + 2000 opening credit + 700 overpaid)", got)
	}
	if err := db.QueryRowContext(ctx, `SELECT orders.customer_credit_to_apply_paise($1, $2)`, tenant, uuid.NewString()).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Errorf("a customer with nothing: %d, want 0", got)
	}
}

// Each arm of orders.customer_credit_to_apply_paise reads its partial index under a custom and a generic plan, beside
// a tail of 5,000 small companies: the receipts' money on account through idx_orders_receipts_customer_on_account,
// the receivables below zero through idx_orders_receivables_tenant_credits. A SQL function with sub-selects is never
// inlined, so a plan of its call shows none of its reads; its body is planned as the catalogue holds it. Each index
// read fixes the company and the customer; no Seq Scan, no Sort. No hints, no enable_* switch.
func TestOrdersCreditToApply_ReadsThePartialIndexes(t *testing.T) {
	t.Parallel()
	dsn := emptyDatabase(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	applyMigrations(t, dsn)
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	const seed = "cta"
	tables := []string{"orders.receipts", "orders.receivables"}
	if _, err := owner.Exec(ctx, `SET session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	// 5 companies md5(seed || k), 30,000 rows of each table over 200 customers md5(seed || 'lead' || j) (a customer is
	// one company's): receipts (one in ten with money on account, one in fifty cancelled, one in fifty held and one in
	// fifty pending for an order), receivables (one in ten an overpaid invoice, one in twenty an opening credit, the
	// rest owed or paid).
	for _, s := range []string{
		`INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise, order_id, earmark,
		        created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
		   SELECT '{}', '{}', md5($1::text || 'rct' || g)::uuid, md5($1::text || (g % 5))::uuid, g + 1, md5($1::text || 'lead' || (1 + g % 200))::uuid, 100, 'neft',
		          current_date - (g % 300),
		          CASE WHEN g % 10 = 0 OR g % 50 = 7 OR g % 25 = 3 THEN 100 ELSE 0 END,
		          CASE WHEN g % 25 = 3 THEN md5($1::text || 'ord' || g)::uuid END,
		          CASE WHEN g % 50 = 3 THEN 'held' WHEN g % 50 = 28 THEN 'pending' ELSE 'none' END,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN g % 50 = 7 THEN now() END, CASE WHEN g % 50 = 7 THEN 'keyed twice' ELSE '' END, CASE WHEN g % 50 = 7 THEN gen_random_uuid() END
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, due_on,
		        billed_paise, received_paise, credited_paise, outstanding_paise, created_by_membership_id)
		   SELECT md5($1::text || (g % 5))::uuid,
		          CASE WHEN g % 20 = 1 THEN NULL ELSE md5($1::text || 'inv' || g)::uuid END,
		          CASE WHEN g % 20 = 1 THEN NULL ELSE md5($1::text || 'ord' || g)::uuid END,
		          CASE WHEN g % 20 = 1 THEN md5($1::text || 'op' || g)::uuid END,
		          md5($1::text || 'lead' || (1 + g % 200))::uuid, 'INV' || g, now() - (g || ' minutes')::interval, current_date - (g % 300) + 30,
		          CASE WHEN g % 20 = 1 THEN -300 ELSE 1000 END,
		          CASE WHEN g % 20 = 1 THEN 0 WHEN g % 10 = 0 THEN 1100 WHEN g % 3 = 0 THEN 1000 ELSE 0 END, 0,
		          CASE WHEN g % 20 = 1 THEN -300 WHEN g % 10 = 0 THEN -100 WHEN g % 3 = 0 THEN 0 ELSE 1000 END, gen_random_uuid()
		   FROM generate_series(0, 29999) g`,
	} {
		if _, err := owner.Exec(ctx, s, seed); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	for _, table := range tables {
		if _, err := owner.Exec(ctx, `ANALYZE `+table); err != nil {
			t.Fatal(err)
		}
	}
	tid := pgtest.Company(seed, 0)
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: tid}, tables...) // and analysed

	var customer, body string
	if err := owner.QueryRow(ctx, `SELECT md5($1::text || 'lead1')::uuid::text`, seed).Scan(&customer); err != nil {
		t.Fatal(err)
	}
	if err := owner.QueryRow(ctx, `SELECT prosrc FROM pg_proc WHERE oid = 'orders.customer_credit_to_apply_paise(uuid, uuid)'::regprocedure`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	body = regexp.MustCompile(`\bp_tenant\b`).ReplaceAllString(body, "$$1::uuid")
	body = regexp.MustCompile(`\bp_customer\b`).ReplaceAllString(body, "$$2::uuid")
	want := []string{"idx_orders_receipts_customer_on_account", "idx_orders_receivables_tenant_credits"}
	for mode, plan := range (pgtest.Statement{SQL: body}).PlanBoth(t, appRoleConn(t, dsn), tid, tid, customer) {
		what := "customer_credit_to_apply_paise " + mode
		if got := pgtest.IndexNames(plan); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s reads %v, want %v:\n%s", what, got, want, plan)
		}
		pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
			for _, banned := range []string{"Seq Scan", "Sort", "Incremental Sort"} {
				if n.NodeType == banned {
					t.Errorf("%s: %s of %s:\n%s", what, n.NodeType, n.Relation, plan)
				}
			}
			if n.IndexName == "" {
				return
			}
			for _, col := range []string{"tenant_id", "customer_lead_id"} {
				if !regexp.MustCompile(`\b` + col + ` = `).MatchString(n.IndexCond) {
					t.Errorf("%s walks %s without fixing %s:\n%s", what, n.IndexName, col, plan)
				}
			}
		})
	}
}

const insertReceiptOrderEffect = `INSERT INTO orders.receipt_order_effects (tenant_id, receipt_id, order_id, status, reason, order_state, occurred_at,
	created_by_membership_id) VALUES ($1, $2, $3, $4, $5, $6, now(), $7)`

// A receipt cancel's order step is recorded once and kept (ADR 0071, ADR 0086): one row per receipt, append-only for the
// role (UPDATE and DELETE are 42501, migration 20261217010013), a failed step says why and an applied one does not, the
// reason and the order's state are in their sets, and the order and the receipt exist.
func TestOrdersReceiptOrderEffectsMigration_AppendOnly(t *testing.T) {
	t.Parallel()
	ctx, db, conn := receiptsDB(t)
	tenant, receipt, order, by := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	ownerRow(ctx, t, db, insertReceiptOrderEffect, tenant, receipt, order, "failed", "order_moved_on", "invoiced", by)
	ownerRow(ctx, t, db, insertReceiptOrderEffect, tenant, uuid.NewString(), order, "applied", "", "cancelled", by)
	ownerRow(ctx, t, db, insertReceiptOrderEffect, tenant, uuid.NewString(), order, "failed", "money_changed", "confirmed", by)
	for _, c := range []struct {
		name, want, constraint string
		args                   []any
	}{
		{"a second row for one receipt", "23505", "receipt_order_effects_pkey", []any{tenant, receipt, order, "applied", "", "invoiced", by}},
		{"failed without a reason", "23514", "orders_receipt_order_effects_reason_check", []any{tenant, uuid.NewString(), order, "failed", "", "invoiced", by}},
		{"applied with a reason", "23514", "orders_receipt_order_effects_reason_check", []any{tenant, uuid.NewString(), order, "applied", "order_moved_on", "invoiced", by}},
		{"a status outside the set", "23514", "receipt_order_effects_status_check", []any{tenant, uuid.NewString(), order, "pending", "", "invoiced", by}},
		{"a reason outside the set", "23514", "receipt_order_effects_reason_check", []any{tenant, uuid.NewString(), order, "failed", "bank_down", "invoiced", by}},
		{"an order state outside the set", "23514", "receipt_order_effects_order_state_check", []any{tenant, uuid.NewString(), order, "applied", "", "lost", by}},
	} {
		requireRefused(t, c.name, ownerErr(ctx, t, db, insertReceiptOrderEffect, c.args...), c.want, c.constraint)
	}
	for _, c := range []struct{ name, want, q string }{
		{"UPDATE as the role", "42501", `UPDATE orders.receipt_order_effects SET status = 'applied' WHERE receipt_id = $1`},
		{"DELETE as the role", "42501", `DELETE FROM orders.receipt_order_effects WHERE receipt_id = $1`},
	} {
		if got, msg := appStatementState(ctx, t, conn, tenant, c.q, receipt); got != c.want {
			t.Errorf("%s: SQLSTATE %q (%s), want %q", c.name, got, msg, c.want)
		}
	}
	got, msg := appStatementState(ctx, t, conn, tenant, insertReceiptOrderEffect, tenant, uuid.NewString(), uuid.NewString(), "applied", "", "invoiced", by)
	if got != "23503" || !strings.Contains(msg, "fk_orders_receipt_order_effects_") {
		t.Errorf("a step of no order or receipt: SQLSTATE %q (%s), want 23503 on a fk_orders_receipt_order_effects_ key", got, msg)
	}
}
