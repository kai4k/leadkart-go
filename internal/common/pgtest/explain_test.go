//go:build integration

// arch-test:no-synctest — pure unit tests of the plan-gate helpers; no goroutines, no time, no DB.
// arch-test:no-timeout-needed — no I/O: the helpers run on fakes and literal EXPLAIN JSON.
// arch-test:raw-sql-reason — unit tests of the SQL-text helpers: the statements are the input under
// test, numbered or recorded by a fake, never run.

package pgtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
)

// failures records what a helper reports instead of failing the test that runs it.
type failures struct {
	testing.TB
	got []string
}

func (f *failures) Helper()                        {}
func (f *failures) Errorf(format string, a ...any) { f.got = append(f.got, fmt.Sprintf(format, a...)) }
func (f *failures) Fatalf(format string, a ...any) { f.Errorf(format, a...) }

func TestStatementArgs_FailsWhenANotNullArgIsLeftOut(t *testing.T) {
	st := numberPlaceholders(`SELECT id FROM t WHERE tenant_id = $1 AND without_lead = sqlc.arg('without_lead')
		AND (sqlc.narg('cursor')::uuid IS NULL OR id > sqlc.narg('cursor')) LIMIT sqlc.arg('page_size')`)
	f := &failures{TB: t}
	st.Args(f, []any{"t1"}, map[string]any{"page_size": 51})
	if len(f.got) != 1 || !strings.Contains(f.got[0], "without_lead") || strings.Contains(f.got[0], "cursor") {
		t.Fatalf("Args without a sqlc.arg reported %q, want one failure naming without_lead only", f.got)
	}
}

func TestStatementArgs_LeavesALeftOutNargNull(t *testing.T) {
	st := numberPlaceholders(`SELECT id FROM t WHERE tenant_id = $1 AND (sqlc.narg('cursor')::uuid IS NULL OR id > sqlc.narg('cursor'))
		LIMIT sqlc.arg('page_size')`)
	f := &failures{TB: t}
	got := st.Args(f, []any{"t1"}, map[string]any{"page_size": 51})
	if len(f.got) != 0 {
		t.Fatalf("Args reported %q for a left-out sqlc.narg", f.got)
	}
	if want := []any{"t1", nil, 51}; !slices.Equal(got, want) {
		t.Fatalf("Args = %v, want %v", got, want)
	}
}

// sqlc accepts a macro's name bare as well as quoted; both spellings of one name are one placeholder
func TestShippedStatement_NumbersBareAndQuotedMacros(t *testing.T) {
	st := numberPlaceholders(`SELECT id FROM t WHERE tenant_id = sqlc.arg(tenant_id)::uuid
		AND (sqlc.narg('actor')::uuid IS NULL OR m.tenant_id = sqlc.arg('tenant_id')::uuid) LIMIT sqlc.arg(page_size)`)
	if want := `SELECT id FROM t WHERE tenant_id = $1::uuid
		AND ($2::uuid IS NULL OR m.tenant_id = $1::uuid) LIMIT $3`; st.SQL != want {
		t.Fatalf("numbered\n%s\nwant\n%s", st.SQL, want)
	}
	f := &failures{TB: t}
	if got, want := st.Args(f, nil, map[string]any{"tenant_id": "t1", "page_size": 51}), []any{"t1", nil, 51}; !slices.Equal(got, want) || len(f.got) != 0 {
		t.Fatalf("Args = %v (failures %q), want %v", got, f.got, want)
	}
}

// sqlc.embed(alias) selects the whole row of a joined table (sqlc expands it to that table's columns); the gate
// plans it as alias.*, which reads the same row
func TestShippedStatement_ExpandsEmbedToTheAliasRow(t *testing.T) {
	st := numberPlaceholders(`SELECT sqlc.embed(a), r.id AS reversed_by_id FROM t a LEFT JOIN t r ON r.of = a.id WHERE a.id = sqlc.arg('id')`)
	if want := `SELECT a.*, r.id AS reversed_by_id FROM t a LEFT JOIN t r ON r.of = a.id WHERE a.id = $1`; st.SQL != want {
		t.Fatalf("numbered\n%s\nwant\n%s", st.SQL, want)
	}
}

// a plan of two reads of the memberships table: the first through keyAt, the second through the primary key
func membershipsPlan(nodeType, keyAt, cond string) string {
	return `[{"Plan": {"Node Type": "Nested Loop", "Plans": [
		{"Node Type": "` + nodeType + `", "Relation Name": "tenant_memberships", "Index Name": "` + keyAt + `", "Index Cond": "` + cond + `"},
		{"Node Type": "Index Scan", "Relation Name": "tenant_memberships", "Index Name": "tenant_memberships_pkey", "Index Cond": "(id = m.reports_to)"}
	]}}]`
}

var membershipKeys = UniqueKeys{Table: "identity.tenant_memberships", Column: "id", Indexes: map[string][]string{
	"tenant_memberships_pkey":  {"id"},
	"uq_memberships_id_tenant": {"id", "tenant_id"},
	"uq_memberships_tenant_id": {"tenant_id", "id"},
}}

func TestRequireProbes_AcceptsAProbeOfAnyUniqueKeyThatFixesTheColumn(t *testing.T) {
	for name, plan := range map[string]string{
		"the primary key":                    membershipsPlan("Index Scan", "tenant_memberships_pkey", "(id = $2)"),
		"a key leading with the column":      membershipsPlan("Index Scan", "uq_memberships_id_tenant", "(id = $1)"),
		"a key whose prefix is fixed before": membershipsPlan("Index Scan", "uq_memberships_tenant_id", "((tenant_id = $1) AND (id = $2))"),
	} {
		f := &failures{TB: t}
		membershipKeys.RequireProbes(f, plan, name)
		if len(f.got) != 0 {
			t.Errorf("%s: RequireProbes reported %q", name, f.got)
		}
	}
}

// A probe fixes a key column by a scalar equality: `col = $1`, `col = m.reports_to`. `col = ANY (...)` compares it
// with an array and reads one row per element, a multi-key read, so it fixes nothing, on an Index Scan and on an
// Index Only Scan alike (final review of apply credit 1, keyprobe). Each refusal is one failure naming its column.
func TestRequireProbes_OnlyAScalarEqualityFixesAKeyColumn(t *testing.T) {
	for name, tc := range map[string]struct {
		plan   string
		reason string // the refusal's reason; empty when the plan is accepted
	}{
		"= $1":                          {membershipsPlan("Index Scan", "tenant_memberships_pkey", "(id = $1)"), ""},
		"= a column of the outer":       {membershipsPlan("Index Scan", "tenant_memberships_pkey", "(id = m.reports_to)"), ""},
		"= ANY ($1)":                    {membershipsPlan("Index Scan", "tenant_memberships_pkey", "(id = ANY ($1))"), "without fixing id"},
		"= ANY of a literal array":      {membershipsPlan("Index Scan", "tenant_memberships_pkey", "(id = ANY ('{11111111-1111-1111-1111-111111111111}'::uuid[]))"), "without fixing id"},
		"= ALL ($1)":                    {membershipsPlan("Index Scan", "tenant_memberships_pkey", "(id = ALL ($1))"), "without fixing id"},
		"the prefix = ANY ($1)":         {membershipsPlan("Index Scan", "uq_memberships_tenant_id", "((tenant_id = ANY ($1)) AND (id = $2))"), "without fixing tenant_id"},
		"the column = ANY, prefix = $1": {membershipsPlan("Index Scan", "uq_memberships_tenant_id", "((tenant_id = $1) AND (id = ANY ($2)))"), "without fixing id"},
		// EXPLAIN (FORMAT JSON) prints the scanned relation's columns bare and another relation's qualified, so a
		// qualified `m.id = ...` is not this read's column, whatever its name
		"another relation's id = $3":        {membershipsPlan("Index Scan", "uq_memberships_tenant_id", "((tenant_id = $1) AND (id = ANY ($2)) AND (is_owner = (m.id = $3)))"), "without fixing id"},
		"another relation's tenant_id = $1": {membershipsPlan("Index Scan", "uq_memberships_tenant_id", "((tenant_id = ANY ($1)) AND (id = $2) AND (is_owner = (m.tenant_id = $3)))"), "without fixing tenant_id"},
	} {
		f := &failures{TB: t}
		membershipKeys.RequireProbes(f, tc.plan, name)
		switch {
		case tc.reason == "" && len(f.got) != 0:
			t.Errorf("%s: RequireProbes reported %q, want it accepted", name, f.got)
		case tc.reason != "" && (len(f.got) != 1 || !strings.Contains(f.got[0], tc.reason)):
			t.Errorf("%s: RequireProbes reported %q, want one failure naming %q", name, f.got, tc.reason)
		}
	}
	// an Index Only Scan of the whole key reads at most one row only when each key column is a scalar
	f := &failures{TB: t}
	reversalKeys.RequireKeyReadsToProbe(f, reversalPlan(`{"Node Type": "Index Only Scan", "Relation Name": "credit_applications", "Index Name": "uq_purchase_credit_applications_reverses", "Index Cond": "((tenant_id = $1) AND (reverses_id = ANY ($2)))"}`), "an index only scan of many keys")
	if len(f.got) != 1 || !strings.Contains(f.got[0], "without fixing reverses_id") {
		t.Errorf("an index only scan of many keys: RequireKeyReadsToProbe reported %q, want one failure naming reverses_id", f.got)
	}
}
func TestRequireProbes_RefusesAnythingButAUniqueKeyProbe(t *testing.T) {
	for name, plan := range map[string]string{
		"a sequential scan":              membershipsPlan("Seq Scan", "", ""),
		"a bitmap scan":                  membershipsPlan("Bitmap Heap Scan", "", "(id = $2)"),
		"an index that is not a key":     membershipsPlan("Index Scan", "idx_memberships_tenant", "(tenant_id = $1)"),
		"a key probe that misses the id": membershipsPlan("Index Scan", "uq_memberships_id_tenant", "(tenant_id = $1)"),
		"a key whose prefix is open":     membershipsPlan("Index Scan", "uq_memberships_tenant_id", "(id = $2)"),
		"a column that only ends in id":  membershipsPlan("Index Scan", "tenant_memberships_pkey", "(tenant_id = $2)"),
		"no read of the table":           `[{"Plan": {"Node Type": "Result"}}]`,
	} {
		f := &failures{TB: t}
		membershipKeys.RequireProbes(f, plan, name)
		if len(f.got) == 0 {
			t.Errorf("%s: RequireProbes accepted\n%s", name, plan)
		}
	}
}

var reversalKeys = UniqueKeys{Table: "purchase.credit_applications", Column: "reverses_id", Indexes: map[string][]string{
	"uq_purchase_credit_applications_reverses": {"tenant_id", "reverses_id"},
}}

// a plan that reads an entry by its primary key and looks its reversal up through the reversal key
func reversalPlan(keyNode string) string {
	return `[{"Plan": {"Node Type": "Nested Loop", "Plans": [
		{"Node Type": "Index Scan", "Relation Name": "credit_applications", "Index Name": "credit_applications_pkey", "Index Cond": "(id = $2)"},
		` + keyNode + `
	]}}]`
}

// An Index Only Scan of a unique key whose every key column is fixed by equality reads at most the one row a
// probe reads: it is the same probe. Anything less (a range, a column left open) walks the key.
func TestRequireKeyReadsToProbe_AcceptsAnIndexOnlyScanWithEveryKeyColumnFixed(t *testing.T) {
	for name, tc := range map[string]struct {
		keyNode string
		reason  string // the refusal's reason; empty when the plan is accepted
	}{
		"an index only scan with every key column fixed": {`{"Node Type": "Index Only Scan", "Relation Name": "credit_applications", "Index Name": "uq_purchase_credit_applications_reverses", "Index Cond": "((tenant_id = $1) AND (reverses_id = a.id))"}`, ""},
		"an index only scan of a range":                  {`{"Node Type": "Index Only Scan", "Relation Name": "credit_applications", "Index Name": "uq_purchase_credit_applications_reverses", "Index Cond": "((tenant_id = $1) AND (reverses_id > a.id))"}`, "without fixing reverses_id"},
		"an index only scan with the company open":       {`{"Node Type": "Index Only Scan", "Relation Name": "credit_applications", "Index Name": "uq_purchase_credit_applications_reverses", "Index Cond": "(reverses_id = a.id)"}`, "without fixing tenant_id"},
		"a sequential scan":                              {`{"Node Type": "Seq Scan", "Relation Name": "credit_applications"}`, "never reads credit_applications"},
	} {
		f := &failures{TB: t}
		reversalKeys.RequireKeyReadsToProbe(f, reversalPlan(tc.keyNode), name)
		switch {
		case tc.reason == "" && len(f.got) != 0:
			t.Errorf("%s: RequireKeyReadsToProbe reported %q, want it accepted", name, f.got)
		case tc.reason != "" && (len(f.got) != 1 || !strings.Contains(f.got[0], tc.reason)):
			t.Errorf("%s: RequireKeyReadsToProbe reported %q, want one failure naming %q", name, f.got, tc.reason)
		}
	}
	// read as every read of the table, the sequential scan is the refusal itself
	f := &failures{TB: t}
	reversalKeys.RequireProbes(f, `[{"Plan": {"Node Type": "Seq Scan", "Relation Name": "credit_applications"}}]`, "a sequential scan")
	if len(f.got) != 1 || !strings.Contains(f.got[0], "by Seq Scan") {
		t.Errorf("a sequential scan: RequireProbes reported %q, want a refusal naming the Seq Scan", f.got)
	}
}

var invoiceKeys = UniqueKeys{Table: "orders.invoices", Column: "id", Indexes: map[string][]string{
	"invoices_pkey":               {"tenant_id", "id"},
	"uq_orders_invoices_id_order": {"tenant_id", "id", "order_id"},
}}

// An Index Only Scan of a wider unique key whose condition fixes every column of another unique key of the table (the
// primary key (tenant_id, id) inside (tenant_id, id, order_id)) reads at most the one row the narrower key names: the
// same probe. One column of the narrower key open, or compared with an array, still walks the wider key.
func TestRequireProbes_AcceptsAnIndexOnlyScanThatFixesAnotherUniqueKey(t *testing.T) {
	for name, tc := range map[string]struct {
		cond   string
		reason string // the refusal's reason; empty when the plan is accepted
	}{
		"the primary key fixed":   {"((tenant_id = $1) AND (id = u.id))", ""},
		"every key column fixed":  {"((tenant_id = $1) AND (id = u.id) AND (order_id = $2))", ""},
		"the company open":        {"(id = u.id)", "without fixing tenant_id"},
		"the id of an array":      {"((tenant_id = $1) AND (id = ANY ($2)))", "without fixing id"},
		"the id a range":          {"((tenant_id = $1) AND (id > $2))", "without fixing id"},
		"only the company is set": {"(tenant_id = $1)", "without fixing id"},
	} {
		f := &failures{TB: t}
		plan := `[{"Plan": {"Node Type": "Index Only Scan", "Relation Name": "invoices", "Index Name": "uq_orders_invoices_id_order", "Index Cond": "` +
			tc.cond + `"}}]`
		invoiceKeys.RequireProbes(f, plan, name)
		switch {
		case tc.reason == "" && len(f.got) != 0:
			t.Errorf("%s: RequireProbes reported %q, want it accepted", name, f.got)
		case tc.reason != "" && (len(f.got) == 0 || !strings.Contains(strings.Join(f.got, "\n"), tc.reason)):
			t.Errorf("%s: RequireProbes reported %q, want a failure naming %q", name, f.got, tc.reason)
		}
	}
}

// an UPDATE of the logins it probes: the ModifyTable node names the table it writes, never a read
func loginsUpdatePlan(scan string) string {
	return `[{"Plan": {"Node Type": "ModifyTable", "Operation": "Update", "Relation Name": "membership_logins", "Plans": [
		{"Node Type": "Nested Loop", "Plans": [
			{"Node Type": "Function Scan"},
			` + scan + `
		]}
	]}}]`
}

var loginKeys = UniqueKeys{Table: "identity.membership_logins", Column: "membership_id", Indexes: map[string][]string{
	"membership_logins_pkey": {"membership_id"},
}}

// Each refusal is one failure that names its reason, so a plan that does not parse cannot pass as refused.
func TestRequireProbes_AnUpdateIsJudgedByItsReadsNotByItsWrite(t *testing.T) {
	for name, tc := range map[string]struct {
		scan   string
		reason string // the refusal's reason; empty when the plan is accepted
	}{
		"its rows probed by the key": {`{"Node Type": "Index Scan", "Relation Name": "membership_logins", "Index Name": "membership_logins_pkey", "Index Cond": "(membership_id = k.id)"}`, ""},
		"its rows scanned":           {`{"Node Type": "Seq Scan", "Relation Name": "membership_logins"}`, "reads membership_logins by Seq Scan"},
		"its rows read as a bitmap":  {`{"Node Type": "Bitmap Heap Scan", "Relation Name": "membership_logins", "Recheck Cond": "(membership_id = ANY ('{11111111-1111-1111-1111-111111111111}'::uuid[]))"}`, "reads membership_logins by Bitmap Heap Scan"},
		"no read under the write":    {`{"Node Type": "Result"}`, "never reads membership_logins"},
	} {
		f := &failures{TB: t}
		loginKeys.RequireProbes(f, loginsUpdatePlan(tc.scan), name)
		switch {
		case tc.reason == "" && len(f.got) != 0:
			t.Errorf("%s: RequireProbes reported %q, want it accepted", name, f.got)
		case tc.reason != "" && (len(f.got) != 1 || !strings.Contains(f.got[0], tc.reason)):
			t.Errorf("%s: RequireProbes reported %q, want one failure naming %q", name, f.got, tc.reason)
		}
	}
}

// a plan that reads the roles of the company by a plain index and then probes one role by a key
func rolesPlan(keyNode string) string {
	return `[{"Plan": {"Node Type": "Nested Loop", "Plans": [
		{"Node Type": "Index Scan", "Relation Name": "roles", "Index Name": "idx_roles_tenant", "Index Cond": "(tenant_id = $1)"},
		` + keyNode + `
	]}}]`
}

var roleKeys = UniqueKeys{Table: "identity.roles", Column: "id", Indexes: map[string][]string{
	"roles_pkey":         {"id"},
	"uq_roles_tenant_id": {"tenant_id", "id"},
}}

func TestRequireKeyReadsToProbe_JudgesOnlyTheReadsThroughAKey(t *testing.T) {
	for name, tc := range map[string]struct {
		keyNode string
		ok      bool
	}{
		"a probe of the primary key":         {`{"Node Type": "Index Scan", "Relation Name": "roles", "Index Name": "roles_pkey", "Index Cond": "(id = ra.role_id)"}`, true},
		"a probe of the wider key":           {`{"Node Type": "Index Scan", "Relation Name": "roles", "Index Name": "uq_roles_tenant_id", "Index Cond": "((tenant_id = $1) AND (id = ra.role_id))"}`, true},
		"the wider key walked by its tenant": {`{"Node Type": "Index Scan", "Relation Name": "roles", "Index Name": "uq_roles_tenant_id", "Index Cond": "(tenant_id = $1)"}`, false},
		"a key read as a bitmap":             {`{"Node Type": "Bitmap Index Scan", "Index Name": "roles_pkey", "Index Cond": "(id = ra.role_id)"}`, false},
		"no read through a key":              {`{"Node Type": "Result"}`, false},
	} {
		f := &failures{TB: t}
		roleKeys.RequireKeyReadsToProbe(f, rolesPlan(tc.keyNode), name)
		if (len(f.got) == 0) != tc.ok {
			t.Errorf("%s: RequireKeyReadsToProbe reported %q, want ok=%v", name, f.got, tc.ok)
		}
	}
}

// execs records the statements a give-back runs, failing the ones named in fail.
type execs struct {
	ran  []string
	fail map[string]bool
	none map[string]bool // statements that remove no row; every other DELETE removes one
	held bool            // whether the table the emptiness probe reads still holds a row
}

func (e *execs) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	e.ran = append(e.ran, sql)
	if e.fail[sql] {
		return pgconn.CommandTag{}, errors.New("boom")
	}
	if strings.HasPrefix(sql, "DELETE") && !e.none[sql] {
		return pgconn.NewCommandTag("DELETE 1"), nil
	}
	return pgconn.CommandTag{}, nil
}

func (e *execs) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	e.ran = append(e.ran, sql)
	return heldRow(e.held)
}

// heldRow is the one row the emptiness probe reads: whether the table holds a row.
type heldRow bool

func (r heldRow) Scan(dest ...any) error {
	*(dest[0].(*bool)) = bool(r)
	return nil
}

func TestGiveBack_DeletesInOrderThenTakesTheStorage(t *testing.T) {
	e := &execs{}
	errs := giveBack(t.Context(), e, []Rows{
		{Table: "orders.payments", Where: "tenant_id = $1", Args: []any{"t1"}},
		{Table: "orders.orders", Where: "tenant_id = $1", Args: []any{"t1"}},
		{Table: "orders.payments", Where: "id IS NULL"},
	})
	want := []string{
		"SET session_replication_role = replica",
		"DELETE FROM orders.payments WHERE tenant_id = $1",
		"DELETE FROM orders.orders WHERE tenant_id = $1",
		"DELETE FROM orders.payments WHERE id IS NULL",
		// TRUNCATE, never VACUUM FULL: a rewrite keeps the dead rows' pages while any other package's
		// transaction is open (see GiveBack), and the next plan gate is priced on them.
		"TRUNCATE orders.payments, orders.orders CASCADE",
		"ANALYZE orders.payments",
		"ANALYZE orders.orders",
	}
	if len(errs) != 0 || !slices.Equal(e.ran, want) {
		t.Fatalf("giveBack ran %q (errors %v), want %q", e.ran, errs, want)
	}
}

func TestGiveBack_ReportsEveryFailureAndStillGivesTheRestBack(t *testing.T) {
	e := &execs{fail: map[string]bool{"DELETE FROM orders.orders WHERE true": true}}
	errs := giveBack(t.Context(), e, []Rows{{Table: "orders.orders", Where: "true"}, {Table: "orders.quotations", Where: "true"}})
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "DELETE FROM orders.orders") {
		t.Fatalf("giveBack errors = %v, want the failed DELETE named", errs)
	}
	if !slices.Contains(e.ran, "ANALYZE orders.quotations") || !slices.Contains(e.ran, "ANALYZE orders.orders") {
		t.Fatalf("giveBack stopped at the first failure: ran %q", e.ran)
	}
}

// A give-back whose DELETE matched nothing while the table still holds rows is reported (re-review 5
// M5): the test has just seeded those rows, so a predicate that matches none (uuid text with dashes
// against an undashed md5) would leave the bulk load for every later gate, unnoticed.
func TestGiveBack_ReportsADeleteThatRemovedNothing(t *testing.T) {
	e := &execs{none: map[string]bool{"DELETE FROM orders.orders WHERE true": true}, held: true}
	errs := giveBack(t.Context(), e, []Rows{{Table: "orders.orders", Where: "true"}})
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "removed no row") {
		t.Fatalf("giveBack errors = %v, want the empty DELETE named", errs)
	}
}

// A DELETE that matched nothing because the table is empty is not a finding: a gate that gives back in
// a loop registers one give-back per round, their cleanups run last first, and the first one registered
// then finds its rows already taken by a later one.
func TestGiveBack_AcceptsADeleteThatRemovedNothingFromAnEmptyTable(t *testing.T) {
	e := &execs{none: map[string]bool{"DELETE FROM orders.orders WHERE true": true}}
	if errs := giveBack(t.Context(), e, []Rows{{Table: "orders.orders", Where: "true"}}); len(errs) != 0 {
		t.Fatalf("giveBack errors = %v, want none for a table with no row left", errs)
	}
}

// A tail copy renames every uuid column per company (so the copied tables still reference each other),
// moves tenant_id to the tail company, keeps every other value, and spreads the companies over the
// template company's rows in turn.
func TestTailInsert_RenamesTheKeysPerCompanyAndKeepsTheRest(t *testing.T) {
	got := tailInsert("crm.reminders", []tailColumn{{"id", true}, {"tenant_id", true}, {"lead_id", true}, {"due_at", false}})
	for _, want := range []string{
		`INSERT INTO crm.reminders ("id", "tenant_id", "lead_id", "due_at")`,
		`SELECT md5($1::text || k || '-' || s."id"::text)::uuid, md5($1::text || k)::uuid, md5($1::text || k || '-' || s."lead_id"::text)::uuid, s."due_at"`,
		`FROM generate_series($2::int, $3::int) k CROSS JOIN generate_series(0, $5::int - 1) g`,
		`JOIN (SELECT *, row_number() OVER (ORDER BY ctid) - 1 AS tail_row FROM crm.reminders WHERE tenant_id = $4::uuid) s`,
		`ON s.tail_row = (k::bigint * $5 + g) % $6::bigint`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("tailInsert =\n%s\nwant it to contain\n%s", got, want)
		}
	}
}

// a nested loop over a list of keys: outer is the loop's outer side, inner its inner side
func lockLoop(outer, inner string) string {
	return `{"Node Type": "Nested Loop", "Plans": [` + outer + `, ` + inner + `]}`
}

// a plan whose root is node
func planOf(node string) string { return `[{"Plan": ` + node + `}]` }

func lockPlan(outer, inner string) string { return planOf(lockLoop(outer, inner)) }

const (
	sortedKeys   = `{"Node Type": "Unique", "Plans": [{"Node Type": "Sort", "Plans": [{"Node Type": "ProjectSet", "Plans": [{"Node Type": "Result"}]}]}]}`
	unsortedKeys = `{"Node Type": "ProjectSet", "Plans": [{"Node Type": "Result"}]}`
	lockedProbe  = `{"Node Type": "Subquery Scan", "Plans": [{"Node Type": "LockRows", "Plans": [{"Node Type": "Index Scan", "Relation Name": "inbox_rows", "Index Name": "inbox_rows_pkey", "Index Cond": "(id = x.id)"}]}]}`
)

func TestRequireLocksInKeyOrder_AcceptsOneLockPerProbeInSortedKeyOrder(t *testing.T) {
	for name, plan := range map[string]string{
		"a lock per probe":           lockPlan(sortedKeys, lockedProbe),
		"under an UPDATE and a join": planOf(`{"Node Type": "ModifyTable", "Plans": [{"Node Type": "Hash Join", "Plans": [` + lockLoop(sortedKeys, lockedProbe) + `, {"Node Type": "Hash"}]}]}`),
		"with a final sort":          planOf(`{"Node Type": "Sort", "Plans": [` + lockLoop(sortedKeys, lockedProbe) + `]}`),
	} {
		f := &failures{TB: t}
		RequireLocksInKeyOrder(f, plan, name)
		if len(f.got) != 0 {
			t.Errorf("%s: RequireLocksInKeyOrder reported %q", name, f.got)
		}
	}
}

func TestRequireLocksInKeyOrder_RefusesAnyOtherLockOrder(t *testing.T) {
	for name, plan := range map[string]string{
		"the keys unsorted":        lockPlan(unsortedKeys, lockedProbe),
		"a lock of the sorted set": `[{"Plan": {"Node Type": "LockRows", "Plans": [{"Node Type": "Sort", "Plans": [{"Node Type": "Bitmap Heap Scan", "Relation Name": "inbox_rows"}]}]}}]`,
		"the inner side hashed":    lockPlan(sortedKeys, `{"Node Type": "Hash", "Plans": [`+lockedProbe+`]}`),
		"a lock on the outer side": lockPlan(`{"Node Type": "LockRows", "Plans": [`+sortedKeys+`]}`, `{"Node Type": "Index Scan"}`),
		"two locks":                lockPlan(`{"Node Type": "LockRows", "Plans": [`+sortedKeys+`]}`, lockedProbe),
		"no lock":                  lockPlan(sortedKeys, `{"Node Type": "Index Scan"}`),
	} {
		f := &failures{TB: t}
		RequireLocksInKeyOrder(f, plan, name)
		if len(f.got) == 0 {
			t.Errorf("%s: RequireLocksInKeyOrder accepted\n%s", name, plan)
		}
	}
}

func TestLiteral_WritesADateAsADateAndAnInfinityAsItself(t *testing.T) {
	for want, v := range map[string]pgtype.Date{
		"'2028-03-31'": {Time: time.Date(2028, 3, 31, 0, 0, 0, 0, time.UTC), Valid: true},
		"'-infinity'":  {InfinityModifier: pgtype.NegativeInfinity, Valid: true},
		"'infinity'":   {InfinityModifier: pgtype.Infinity, Valid: true},
		"NULL":         {},
	} {
		if got := literal(v); got != want {
			t.Errorf("literal(%+v) = %s, want %s", v, got, want)
		}
	}
}

// A pgtype wrapper is what pgconv hands a gate's args, and the generic plan EXECUTEs those args as literals:
// the wrapper must render its own value, not the struct's formatting.
func TestLiteral_WritesAPgtypeWrapperAsItsValue(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for want, v := range map[string]any{
		"'2026-01-02T03:04:05Z'":                 pgconv.PgRequiredTimestamp(at),
		"NULL":                                   pgtype.Timestamptz{},
		"'11111111-2222-3333-4444-555555555555'": pgconv.PgUUID(uuid.MustParse("11111111-2222-3333-4444-555555555555")),
	} {
		if got := literal(v); got != want {
			t.Errorf("literal(%#v) = %s, want %s", v, got, want)
		}
	}
}

// RequireSeekWalk accepts a seek walk (a Recursive Union whose index reads are Index Scans under a Limit with
// the keysets in their Index Cond, one sort of walked keys, the rows read back by their key) and refuses each
// way a plan can fail to be one, with the rule's own message.
func TestRequireSeekWalk_RefusesEachRuleItEnforces(t *testing.T) {
	const keyRead = `{"Node Type": "Index Scan", "Relation Name": "batches", "Index Name": "pkey"}`
	seekOn := func(index, cond string) string {
		return `{"Node Type": "Limit", "Plans": [{"Node Type": "Index Scan", "Relation Name": "batches", "Index Name": "` + index + `", "Index Cond": "` + cond + `"}]}`
	}
	// plan: a Recursive Union of seeks, the walked keys sorted over a CTE, then the rows read back
	plan := func(union, sorted, readBack string) string {
		return `[{"Plan": {"Node Type": "Nested Loop", "Plans": [` + sorted + `, ` + union + `, ` + readBack + `]}}]`
	}
	union := func(seek string) string { return `{"Node Type": "Recursive Union", "Plans": [` + seek + `]}` }
	keySort := `{"Node Type": "Sort", "Plans": [{"Node Type": "CTE Scan"}]}`
	good := seekOn("ix", "((p = $1) AND (id < w.id))")
	for name, tc := range map[string]struct {
		plan string
		want string // "" = accepted
	}{
		"a seek walk":                    {plan(union(good), keySort, keyRead), ""},
		"no recursive walk":              {plan(`{"Node Type": "Result"}`, keySort, keyRead), "not a recursive walk of seeks"},
		"a bitmap scan of the rows":      {plan(union(good), `{"Node Type": "Bitmap Heap Scan", "Relation Name": "batches"}`, keyRead), "not a seek"},
		"a sequential scan":              {plan(union(good), `{"Node Type": "Seq Scan", "Relation Name": "batches"}`, keyRead), "not a seek"},
		"a sort of table rows":           {plan(union(good), `{"Node Type": "Sort", "Plans": [{"Node Type": "Index Scan", "Relation Name": "batches", "Index Name": "pkey"}]}`, keyRead), "sorts rows of a table"},
		"a read of the index not a seek": {plan(union(`{"Node Type": "Nested Loop", "Plans": [{"Node Type": "Index Scan", "Relation Name": "batches", "Index Name": "ix", "Index Cond": "id <"}]}`), keySort, keyRead), "not a LIMIT 1 seek"},
		"a keyset missing from the cond": {plan(union(seekOn("ix", "(p = $1)")), keySort, keyRead), `keyset "id <" is not in the Index Cond`},
		"another index read beside":      {plan(union(good), keySort, `{"Node Type": "Index Scan", "Relation Name": "batches", "Index Name": "other"}`), "want exactly"},
		"the index not read":             {plan(union(seekOn("other", "id <")), keySort, keyRead), "want exactly"},
	} {
		f := &failures{TB: t}
		RequireSeekWalk(f, tc.plan, "ix", []string{"id <"}, "pkey")
		switch {
		case tc.want == "" && len(f.got) != 0:
			t.Errorf("%s: refused: %q", name, f.got)
		case tc.want != "" && !slices.ContainsFunc(f.got, func(m string) bool { return strings.Contains(m, tc.want) }):
			t.Errorf("%s: want a finding containing %q, got %q", name, tc.want, f.got)
		}
	}
}
