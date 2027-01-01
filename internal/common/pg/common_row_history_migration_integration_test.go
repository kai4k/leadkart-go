//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against a database of its own on the permanent test server.
// arch-test:raw-sql-reason — goose schema-migration test: raw statements are the subject, run as the owner
// and as the application to show what the triggers record and what the privileges refuse.
package pg_test

import (
	"bufio"
	"context"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/actclaim"
	"github.com/leadkart/leadkart-go/internal/common/actor"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

type historyRow struct {
	Table, Operation, Actor, DBRole string
	Tenant, Operator, Correlation   *string
	Key, Old, New                   map[string]any
}

// historyOf reads the history of one table, oldest first, as the schema owner.
func historyOf(ctx context.Context, t *testing.T, owner *pgx.Conn, table string) []historyRow {
	t.Helper()
	rows, err := owner.Query(ctx, `
		SELECT table_name, operation, actor_id, db_role, tenant_id::text, act_operator_id, correlation_id,
		       row_key, old_values, new_values
		  FROM common.row_history WHERE table_name = $1 ORDER BY id`, table)
	if err != nil {
		t.Fatalf("read history: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[historyRow])
	if err != nil {
		t.Fatalf("read history: %v", err)
	}
	return out
}

func connect(ctx context.Context, t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.WithoutCancel(ctx)) })
	return conn
}

func execOK(ctx context.Context, t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

const insertPerson = `INSERT INTO identity.persons (id, email, first_name, last_name, created_at)
	VALUES ($1, $2, 'First', 'Last', now())`

// An owner-role session (a backfill or manual SQL) writes history as "system", old and new.
func TestRowHistoryRecordsOwnerWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner := connect(ctx, t, testDB.Database(t).OwnerDSN)
	var ownerRole string
	if err := owner.QueryRow(ctx, `SELECT session_user`).Scan(&ownerRole); err != nil {
		t.Fatal(err)
	}
	tenant, id := uuid.NewString(), uuid.NewString()

	execOK(ctx, t, owner, `INSERT INTO identity.tenants (id, slug, legal_name, display_name, status, created_at)
		VALUES ($1, 'acme', 'Acme Pharma', 'Acme', 'active', now())`, tenant)
	execOK(ctx, t, owner, `INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, created_at, updated_at, created_by_membership_id)
		VALUES ($1, $2, 'Old Name', 'supplier', '27', now(), now(), $3)`, id, tenant, uuid.New())
	execOK(ctx, t, owner, `UPDATE purchase.suppliers SET name = 'New Name' WHERE id = $1`, id)
	execOK(ctx, t, owner, `UPDATE purchase.suppliers SET name = name WHERE id = $1`, id) // changes nothing
	execOK(ctx, t, owner, `DELETE FROM purchase.suppliers WHERE id = $1`, id)

	got := historyOf(ctx, t, owner, "purchase.suppliers")
	if len(got) != 3 {
		t.Fatalf("history rows = %d, want insert, update, delete: %+v", len(got), got)
	}
	for i, h := range got {
		if h.Actor != "system" || h.DBRole != ownerRole || h.Operator != nil || h.Correlation != nil {
			t.Errorf("row %d: actor %q role %q operator %v correlation %v", i, h.Actor, h.DBRole, h.Operator, h.Correlation)
		}
		if h.Tenant == nil || *h.Tenant != tenant {
			t.Errorf("row %d: tenant = %v", i, h.Tenant)
		}
		if diff := cmp.Diff(map[string]any{"id": id}, h.Key); diff != "" {
			t.Errorf("row %d key (-want +got):\n%s", i, diff)
		}
	}
	insert, update, del := got[0], got[1], got[2]
	if insert.Operation != "INSERT" || insert.Old != nil || insert.New["name"] != "Old Name" {
		t.Errorf("insert = %+v", insert)
	}
	if _, ok := insert.New["name_key"]; ok {
		t.Error("the generated column name_key is stored")
	}
	if update.Operation != "UPDATE" {
		t.Errorf("update = %+v", update)
	}
	if diff := cmp.Diff(map[string]any{"name": "Old Name"}, update.Old); diff != "" {
		t.Errorf("update old (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[string]any{"name": "New Name"}, update.New); diff != "" {
		t.Errorf("update new (-want +got):\n%s", diff)
	}
	if del.Operation != "DELETE" || del.New != nil || del.Old["name"] != "New Name" {
		t.Errorf("delete = %+v", del)
	}
}

// A left-out column is never stored, and a change of it alone writes nothing.
func TestRowHistorySkipsLeftOutColumns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner := connect(ctx, t, testDB.Database(t).OwnerDSN)
	id := uuid.NewString()
	execOK(ctx, t, owner, insertPerson, id, "a@example.test")
	execOK(ctx, t, owner, `UPDATE identity.persons SET current_sessions = '{"s":{}}' WHERE id = $1`, id)

	got := historyOf(ctx, t, owner, "identity.persons")
	if len(got) != 1 {
		t.Fatalf("history rows = %d, want the insert only: %+v", len(got), got)
	}
	if _, ok := got[0].New["current_sessions"]; ok || got[0].Tenant != nil {
		t.Errorf("insert = %+v", got[0])
	}
}

// Both places the Transactor begins a transaction name the actor, the operator and the request; the next
// transaction on the same connection names none of them.
func TestRowHistoryNamesWhoChanged(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := testDB.Database(t)
	owner := connect(ctx, t, database.OwnerDSN)
	cfg, err := pgxpool.ParseConfig(database.AppDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	tx := pg.NewTransactor(pool)

	person, operator, request := uuid.NewString(), uuid.NewString(), uuid.NewString()
	who := actor.WithCorrelation(actor.WithPerson(ctx, person), request)
	who = actclaim.WithContext(who, actclaim.Claim{OperatorID: operator, SessionID: uuid.NewString()})

	insert := func(id string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, q pgx.Tx) error {
			_, err := q.Exec(ctx, insertPerson, id, id+"@example.test")
			return err
		}
	}
	if err := tx.WithinTxPgx(who, pg.TxScopePlatform, insert(uuid.NewString())); err != nil {
		t.Fatalf("platform tx: %v", err)
	}
	if err := tx.WithinTxPgxTenant(who, tenancy.ID(uuid.NewString()), insert(uuid.NewString())); err != nil {
		t.Fatalf("tenant tx: %v", err)
	}
	if err := tx.WithinTxPgx(ctx, pg.TxScopePlatform, insert(uuid.NewString())); err != nil {
		t.Fatalf("anonymous tx: %v", err)
	}

	got := historyOf(ctx, t, owner, "identity.persons")
	if len(got) != 3 {
		t.Fatalf("history rows = %d, want 3", len(got))
	}
	for i, h := range got[:2] {
		if h.Actor != person || h.Operator == nil || *h.Operator != operator || h.Correlation == nil || *h.Correlation != request || h.DBRole != "leadkart_app" {
			t.Errorf("row %d = actor %q operator %v correlation %v role %q", i, h.Actor, h.Operator, h.Correlation, h.DBRole)
		}
	}
	if h := got[2]; h.Actor != "system" || h.Operator != nil || h.Correlation != nil {
		t.Errorf("anonymous row = actor %q operator %v correlation %v", h.Actor, h.Operator, h.Correlation)
	}
}

// The application only reads history, and only a platform session sees it.
func TestRowHistoryIsReadOnlyAndPlatformOnly(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := testDB.Database(t)
	owner := connect(ctx, t, database.OwnerDSN)
	app := connect(ctx, t, database.AppDSN)
	tenant := uuid.NewString()
	execOK(ctx, t, owner, `INSERT INTO identity.tenants (id, slug, legal_name, display_name, status, created_at)
		VALUES ($1, 'acme', 'Acme Pharma', 'Acme', 'active', now())`, tenant)

	count := func(setting, value string) (n int) {
		t.Helper()
		err := pgx.BeginFunc(ctx, app, func(q pgx.Tx) error {
			if _, err := q.Exec(ctx, `SELECT set_config($1, $2, true)`, setting, value); err != nil {
				return err
			}
			return q.QueryRow(ctx, `SELECT count(*) FROM common.row_history`).Scan(&n)
		})
		if err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	if n := count(pg.GUCTenantID, tenant); n != 0 {
		t.Errorf("a tenant session sees %d history rows", n)
	}
	if n := count(pg.GUCIsPlatform, "true"); n != 1 {
		t.Errorf("a platform session sees %d history rows, want 1", n)
	}
	for _, sql := range []string{
		`INSERT INTO common.row_history (table_name, row_key, actor_id, db_role, operation) VALUES ('x', '{}', 'system', 'x', 'INSERT')`,
		`UPDATE common.row_history SET actor_id = 'x'`,
		`DELETE FROM common.row_history`,
		`TRUNCATE common.row_history`,
		// Attaching the definer function to a table of its own would let it write forged history.
		`CREATE TEMP TABLE forged (id int);
		 CREATE TRIGGER forged AFTER INSERT ON forged FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', '', '')`,
	} {
		if _, err := app.Exec(ctx, sql); err == nil {
			t.Errorf("the application ran %q", sql)
		}
	}
}

// The Down refuses while history exists (ADR 0071) and leaves nothing behind once it is empty.
func TestRowHistoryMigration_DownRefusesWithRows(t *testing.T) {
	t.Parallel()
	const kept, before = 20270101173756, 20270101000002
	ctx, db, dir := openingMigrationDB(t, kept)
	exec(ctx, t, db, insertPerson, uuid.NewString(), "a@example.test")

	err := goose.DownToContext(ctx, db, dir, before)
	if err == nil || !strings.Contains(err.Error(), "change history exists") {
		t.Fatalf("down with history: %v, want the guard's refusal", err)
	}
	exec(ctx, t, db, `DELETE FROM common.row_history`)
	if err := goose.DownToContext(ctx, db, dir, before); err != nil {
		t.Fatalf("down once empty: %v", err)
	}
}

const rowHistoryList = "testdata/row_history_tables.txt"

// secretLooking names a column whose value must not be copied into history unless it is listed in notSecret.
var secretLooking = regexp.MustCompile(`_hash|token|secret|password`)

// notSecret are kept columns that only sound like secrets: "token" is the advance money on an order, and the
// password_* columns are the company's password policy.
var notSecret = []string{
	"identity.tenants.password_min_length", "identity.tenants.password_require_uppercase",
	"identity.tenants.password_require_lowercase", "identity.tenants.password_require_digit",
	"identity.tenants.password_require_symbol", "identity.tenants.password_max_failed_attempts",
	"identity.tenants.password_lockout_minutes",
	"orders.orders.token_receipt_id", "orders.orders.token_payment_id", "orders.receipts.token_requested_at",
}

type classified struct {
	recorded   bool
	kept, left []string
}

func readRowHistoryList(t *testing.T) map[string]classified {
	t.Helper()
	f, err := os.Open(rowHistoryList)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	out := map[string]classified{}
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		line := lines.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var c classified
		name, reason, notRecorded := strings.Cut(line, " = ")
		if !notRecorded {
			var cols string
			var ok bool
			if name, cols, ok = strings.Cut(line, ": "); !ok {
				t.Fatalf("%s: bad line %q", rowHistoryList, line)
			}
			c.recorded = true
			for _, col := range strings.Fields(cols) {
				if left, ok := strings.CutPrefix(col, "-"); ok {
					c.left = append(c.left, left)
				} else {
					c.kept = append(c.kept, col)
				}
			}
		} else if reason == "" {
			t.Errorf("%s: %s is not recorded without a reason", rowHistoryList, name)
		}
		if _, dup := out[name]; dup {
			t.Errorf("%s: %s is listed twice", rowHistoryList, name)
		}
		out[name] = c
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

type catalogTable struct {
	name, key, trigger string
	columns            []string // generated columns are not history
}

// TestRowHistoryClassification holds every table of the migrated database to rowHistoryList, and every
// recorded table to its trigger.
func TestRowHistoryClassification(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	list := readRowHistoryList(t)
	tables := catalogTables(ctx, t, testDB.Database(t).OwnerDSN)

	seen := map[string]bool{}
	for _, tbl := range tables {
		seen[tbl.name] = true
		c, ok := list[tbl.name]
		if !ok {
			t.Errorf("table %s is not classified for change history: add it to internal/common/pg/%s, either as recorded (with a row_history trigger in a migration) or as not recorded (with a reason)", tbl.name, rowHistoryList)
			continue
		}
		if !c.recorded {
			if tbl.trigger != "" {
				t.Errorf("%s is listed as not recorded but has a row_history trigger", tbl.name)
			}
			continue
		}
		listed := slices.Concat(c.kept, c.left)
		for _, col := range tbl.columns {
			if !slices.Contains(listed, col) {
				t.Errorf("column %s.%s is not classified for change history: add it to internal/common/pg/%s as kept, or as -%s (left out, and then in the table's trigger)", tbl.name, col, rowHistoryList, col)
			}
		}
		for _, col := range listed {
			if !slices.Contains(tbl.columns, col) {
				t.Errorf("%s lists %s.%s, which is not a stored column", rowHistoryList, tbl.name, col)
			}
		}
		for _, col := range c.kept {
			if secretLooking.MatchString(col) && !slices.Contains(notSecret, tbl.name+"."+col) {
				t.Errorf("%s.%s looks like a secret and would be copied into history: leave it out", tbl.name, col)
			}
		}
		tenant := ""
		switch {
		case slices.Contains(tbl.columns, "tenant_id"):
			tenant = "tenant_id"
		case tbl.name == "identity.tenants":
			tenant = "id"
		}
		want := "AFTER INSERT OR DELETE OR UPDATE FOR EACH ROW " + tbl.key + "|" + tenant + "|" + strings.Join(c.left, ",")
		if tbl.trigger != want {
			t.Errorf("%s: row_history trigger = %q, want %q", tbl.name, tbl.trigger, want)
		}
	}
	for name := range list {
		if !seen[name] {
			t.Errorf("%s lists %s, which is not a table", rowHistoryList, name)
		}
	}
}

// catalogTables reads every application table, and the enabled row_history trigger on it as
// "<when> <key>|<tenant column>|<left out>".
func catalogTables(ctx context.Context, t *testing.T, dsn string) []catalogTable {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `
		SELECT n.nspname || '.' || c.relname,
		       ARRAY(SELECT a.attname::text FROM pg_attribute a
		              WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = ''
		              ORDER BY a.attnum),
		       coalesce((SELECT string_agg(a.attname::text, ',' ORDER BY k.ord)
		                   FROM pg_index i
		                   CROSS JOIN LATERAL unnest(i.indkey::int2[]) WITH ORDINALITY k(attnum, ord)
		                   JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
		                  WHERE i.indrelid = c.oid AND i.indisprimary), ''),
		       coalesce((SELECT CASE WHEN tg.tgtype = 29 AND tg.tgenabled = 'O' THEN 'AFTER INSERT OR DELETE OR UPDATE FOR EACH ROW '
		                             ELSE 'wrong timing or disabled ' END
		                        || array_to_string((string_to_array(encode(tg.tgargs, 'escape'), '\000'))[1:tg.tgnargs], '|')
		                   FROM pg_trigger tg WHERE tg.tgrelid = c.oid AND tg.tgname = 'row_history'), '')
		  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition AND n.nspname = ANY($1)
		 ORDER BY 1`, pg.ApplicationSchemas())
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (catalogTable, error) {
		var c catalogTable
		err := row.Scan(&c.name, &c.columns, &c.key, &c.trigger)
		return c, err
	})
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	return tables
}
