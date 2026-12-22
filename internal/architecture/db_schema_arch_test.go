// db_schema_arch_test.go — Principle 11: DB Schema Hygiene.
//
// Per ADR 0001 (modular monolith — one schema per BC), ADR 0005
// (goose migrations), ADR 0006 (RLS), ADR 0008 (outbox), ADR 0027
// (outbox doubles as audit), ADR 0038 (keyset pagination), Brandur
// "Postgres for everything" + the postgres canonical-naming guide
// (every constraint named explicitly).
//
// Tests in this file:
//   66. TestArch_OutboxTableSchema             (relocated from EDA)
//   67. TestArch_NoCrossSchemaJoins            (relocated from EDA)
//   67b. TestArch_NoCrossSchemaForeignKeys
//   68. TestArch_EveryTableHasPrimaryKey
//   69. TestArch_TimestampsAreTimestamptz
//   70. TestArch_MoneyColumnsAreBigint
//   71. TestArch_SoftDeleteColumnConsistent
//   72. TestArch_IndexNamingConvention
//   73. TestArch_EveryMigrationHasDownSection
//   74. TestArch_MigrationFilenameFormat
//   75. TestArch_PartialUniqueIndexWithSoftDelete
//   76. TestArch_AuditChainColumnsOnTenantTables
//   77. TestArch_SqlcQueriesParameterized
//   78. TestArch_NoDropTableWithoutADRRef
//   79. TestArch_PgTrgmExtensionDeclared
//   80. TestArch_NoTextWhereVarcharSufficient

package architecture_test

import (
	"cmp"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// loadMigrations returns (filename, content) for every migrations/*.sql.
func loadMigrations(t *testing.T) []struct {
	path string
	text string
} {
	t.Helper()
	type entry struct {
		path string
		text string
	}
	var out []entry
	entries, err := readDirSafe(migrationsDir(t))
	if err != nil {
		t.Fatalf("read migrations/: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		path := filepath.Join(migrationsDir(t), e.Name())
		raw, rerr := readFileBytes(path)
		if rerr != nil {
			t.Errorf("read %s: %v", path, rerr)
			continue
		}
		out = append(out, entry{path: path, text: string(raw)})
	}
	// Convert anonymous struct to result type.
	result := make([]struct {
		path string
		text string
	}, len(out))
	for i, e := range out {
		result[i] = struct {
			path string
			text string
		}{path: e.path, text: e.text}
	}
	return result
}

// ----------------------------------------------------------------------------
// Test 66: TestArch_OutboxTableSchema
// ----------------------------------------------------------------------------
//
// Per ADR 0064/0067 the outbox is ONE shared relay table (common.outbox)
// drained by the Watermill library Forwarder + watermill-sql queue schema.
// This gate enforces the post-0064 invariants:
//
//   - There is exactly ONE outbox table, and it is common.outbox (the old
//     per-module identity/platform/crm/inventory.outbox tables are gone —
//     the destination topic + tenant/occurred_at/act_* travel in the
//     forwarder envelope / message metadata, not as columns).
//   - common.outbox declares the watermill-sql PostgreSQLQueueSchema column
//     set so the library publisher + subscriber stay drop-in compatible:
//     offset, uuid, payload, metadata, acked, created_at.
//
// Replaces the pre-0064 shape (id/occurred_at/topic/payload/forwarded_at,
// per-module). ADR 0027's "outbox doubles as audit log" was retired by
// ADR 0027 Amd1 + 0064 — audit lives in common.audit_log_entry.
func TestArch_OutboxTableSchema(t *testing.T) {
	t.Parallel()

	tableRE := regexp.MustCompile(`(?is)CREATE TABLE\s+(\w+)\.outbox\s*\((.*?)\);`)
	required := []string{"offset", "uuid", "payload", "metadata", "acked", "created_at"}

	type outboxTable struct {
		file   string
		schema string
		body   string
	}
	var found []outboxTable
	for _, m := range loadMigrations(t) {
		for _, mm := range tableRE.FindAllStringSubmatch(m.text, -1) {
			found = append(found, outboxTable{file: m.path, schema: mm[1], body: strings.ToLower(mm[2])})
		}
	}

	if len(found) == 0 {
		t.Fatal("no CREATE TABLE *.outbox found — expected exactly one (common.outbox per ADR 0064)")
	}
	for _, o := range found {
		if o.schema != "common" {
			t.Errorf("%s — per-module %s.outbox is forbidden; ADR 0064 mandates ONE shared common.outbox relay", o.file, o.schema)
			continue
		}
		var missing []string
		for _, col := range required {
			if !regexp.MustCompile(`(?m)\b` + col + `\b`).MatchString(o.body) {
				missing = append(missing, col)
			}
		}
		if len(missing) > 0 {
			t.Errorf("%s — common.outbox missing watermill-sql queue columns: %v (need %v)", o.file, missing, required)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 67: TestArch_NoCrossSchemaJoins (relocated from EDA)
// ----------------------------------------------------------------------------
//
// Per ADR 0001 + ADR 0006: each module owns its Postgres schema; no
// cross-schema joins. Cross-module reads happen via outbox events
// into CQRS projections (ADR 0041), never via direct JOIN.
func TestArch_NoCrossSchemaJoins(t *testing.T) {
	t.Parallel()

	fromRE := regexp.MustCompile(`(?i)\bFROM\s+([a-zA-Z_][a-zA-Z0-9_]*)\.[a-zA-Z_][a-zA-Z0-9_]*`)
	joinRE := regexp.MustCompile(`(?i)\bJOIN\s+([a-zA-Z_][a-zA-Z0-9_]*)\.[a-zA-Z_][a-zA-Z0-9_]*`)

	// arch-relaxation: TestArch_NoCrossSchemaJoins | Schemas that are no module's private schema: common, app, catalog schemas and shared reference data (BRD §8.5).
	allowedNonModule := map[string]bool{
		"common":             true,
		"app":                true,
		"pg_catalog":         true,
		"information_schema": true,
		"public":             true,
		// shared.* is platform reference data (BRD §8.5): no tenant, no RLS, written only by
		// migrations, read-only to every module. It is no module's private schema.
		"shared": true,
	}

	type violation struct {
		file   string
		schema string
		clause string
	}
	var violations []violation

	for _, mod := range modulesUnderInternal(t) {
		sqlDir := filepath.Join(internalDir(t), mod, "adapters", "sql")
		entries, err := readDirSafe(sqlDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
				continue
			}
			path := filepath.Join(sqlDir, e.Name())
			raw, rerr := readFileBytes(path)
			if rerr != nil {
				t.Errorf("read %s: %v", path, rerr)
				continue
			}
			s := stripSQLComments(string(raw))
			for _, m := range fromRE.FindAllStringSubmatch(s, -1) {
				schema := strings.ToLower(m[1])
				if schema != mod && !allowedNonModule[schema] {
					violations = append(violations, violation{file: path, schema: m[1], clause: "FROM"})
				}
			}
			for _, m := range joinRE.FindAllStringSubmatch(s, -1) {
				schema := strings.ToLower(m[1])
				if schema != mod && !allowedNonModule[schema] {
					violations = append(violations, violation{file: path, schema: m[1], clause: "JOIN"})
				}
			}
		}
	}

	if len(violations) > 0 {
		t.Logf("CROSS-SCHEMA JOIN VIOLATIONS — %d", len(violations))
		t.Logf("Per ADR 0001 + 0006: each module owns its schema. Cross-")
		t.Logf("module reads MUST flow through outbox → subscriber → projection.")
		for _, v := range violations {
			t.Errorf("%s — %s clause references schema %q", v.file, v.clause, v.schema)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 67b: TestArch_NoCrossSchemaForeignKeys
// ----------------------------------------------------------------------------
//
// Each module's schema is treated as a separate database (owner decision
// 2026-12-15; ADR 0001, ADR 0086). A foreign key cannot span databases, so no
// migration may add a REFERENCES from one module's table to another module's.
// The other module's id stays a plain column, kept consistent by events.
// The eight references that exist today stay; they are dropped only if identity
// is ever split out. The list may only shrink: a new pair fails, and so does
// an entry no migration declares any more.
func TestArch_NoCrossSchemaForeignKeys(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoCrossSchemaForeignKeys", checkNoCrossSchemaForeignKeys)
}

// arch-relaxation: TestArch_NoCrossSchemaForeignKeys | The eight foreign keys to identity.tenants that predate the separate-database rule (owner 2026-12-15); dropped only if identity is split out, never extended.
var knownCrossSchemaFKs = map[string]bool{
	"migrations/20260603000001_inventory_init.sql:inventory.products->identity.tenants":                           true,
	"migrations/20260605000002_inventory_reorder_and_refdata.sql:inventory.alert_emissions->identity.tenants":     true,
	"migrations/20260605000007_notifications_init.sql:notifications.notifications->identity.tenants":              true,
	"migrations/20261123000001_companysettings_init.sql:companysettings.commerce_policy->identity.tenants":        true,
	"migrations/20261123000001_companysettings_init.sql:companysettings.gst_rates->identity.tenants":              true,
	"migrations/20261123000001_companysettings_init.sql:companysettings.policy_history->identity.tenants":         true,
	"migrations/20261130040006_companysettings_bank_accounts.sql:companysettings.bank_accounts->identity.tenants": true,
	"migrations/20261212090003_inventory_stock_requests.sql:inventory.stock_requests->identity.tenants":           true,
}

var (
	fkStatementTableRE = regexp.MustCompile(`(?is)^\s*(?:CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?|ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?)"?([a-z_][a-z0-9_]*)"?\."?([a-z_][a-z0-9_]*)"?`)
	fkReferencesRE     = regexp.MustCompile(`(?is)\bREFERENCES\s+"?([a-z_][a-z0-9_]*)"?\."?([a-z_][a-z0-9_]*)"?`)
	// fkSharedSchemas are no module's private schema (the same set TestArch_NoCrossSchemaJoins allows).
	fkSharedSchemas = map[string]bool{"common": true, "shared": true, "public": true}
)

// crossSchemaFKs returns "src.table->ref.table" for every REFERENCES in the Up section of one migration
// whose table sits in another module's schema than the table the statement creates or alters. Comments are
// stripped and names compare case-insensitively.
func crossSchemaFKs(migration string) []string {
	up, _ := splitGooseUpDown(migration)
	var out []string
	for stmt := range strings.SplitSeq(stripSQLComments(up), ";") {
		src := fkStatementTableRE.FindStringSubmatch(stmt)
		if src == nil {
			continue
		}
		srcSchema, srcTable := strings.ToLower(src[1]), strings.ToLower(src[2])
		for _, ref := range fkReferencesRE.FindAllStringSubmatch(stmt, -1) {
			refSchema, refTable := strings.ToLower(ref[1]), strings.ToLower(ref[2])
			if refSchema == srcSchema || fkSharedSchemas[refSchema] {
				continue
			}
			pair := srcSchema + "." + srcTable + "->" + refSchema + "." + refTable
			if !slices.Contains(out, pair) {
				out = append(out, pair)
			}
		}
	}
	return out
}

func checkNoCrossSchemaForeignKeys(t *testing.T, root, _ string) []finding {
	t.Helper()
	dir := filepath.Join(root, "migrations")
	entries, err := readDirSafe(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var out []finding
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		raw, err := readFileBytes(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		for _, pair := range crossSchemaFKs(string(raw)) {
			key := "migrations/" + e.Name() + ":" + pair
			seen[key] = true
			if !knownCrossSchemaFKs[key] {
				out = append(out, finding{key: key, msg: "a foreign key across module schemas. Each schema is a separate database (ADR 0001, ADR 0086): keep the other module's id as a plain column and follow it by events"})
			}
		}
	}
	if root == repoRoot(t) {
		for key := range knownCrossSchemaFKs {
			if !seen[key] {
				out = append(out, finding{key: "stale:" + key, msg: "is in knownCrossSchemaFKs but no migration declares it; remove the entry"})
			}
		}
	}
	return out
}

// TestMeta_CrossSchemaFKParser pins what crossSchemaFKs reads.
func TestMeta_CrossSchemaFKParser(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		sql  string
		want []string
	}{
		{"inline reference", "-- +goose Up\nCREATE TABLE a.t (x uuid REFERENCES b.u(id));", []string{"a.t->b.u"}},
		{"alter add constraint", "-- +goose Up\nALTER TABLE IF EXISTS ONLY a.t ADD CONSTRAINT fk FOREIGN KEY (x)\n REFERENCES B.U (id);", []string{"a.t->b.u"}},
		{"same schema ignored", "-- +goose Up\nCREATE TABLE a.t (x uuid REFERENCES a.u(id));", nil},
		{"shared schema ignored", "-- +goose Up\nCREATE TABLE a.t (x uuid REFERENCES common.u(id));", nil},
		{"comment ignored", "-- +goose Up\nCREATE TABLE a.t (\n -- x uuid REFERENCES b.u(id),\n /* y REFERENCES b.v(id) */\n z int);", nil},
		{"down section ignored", "-- +goose Up\nSELECT 1;\n-- +goose Down\nCREATE TABLE a.t (x uuid REFERENCES b.u(id));", nil},
		{"two tables, one pair twice", "-- +goose Up\nCREATE TABLE a.t (x uuid REFERENCES b.u(id), y uuid REFERENCES b.u(id));\nCREATE TABLE a.s (x uuid REFERENCES c.v(id));", []string{"a.t->b.u", "a.s->c.v"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := crossSchemaFKs(tc.sql); !slices.Equal(got, tc.want) {
				t.Errorf("crossSchemaFKs = %v, want %v", got, tc.want)
			}
		})
	}
}

// ----------------------------------------------------------------------------
// Test 68: TestArch_EveryTableHasPrimaryKey
// ----------------------------------------------------------------------------
//
// Every table has a PRIMARY KEY once every migration has run. Without one,
// postgres queries can return duplicate rows + replication ordering breaks.
// The gate reads every statement of every Up section in order, not only the
// CREATE TABLE text: a later `ALTER TABLE … DROP CONSTRAINT <pk>` (or a DROP
// COLUMN of a key column) with no ADD PRIMARY KEY after it leaves the table
// without a key (X4E-5 N-1, Task X5). A CREATE TABLE in a Down section
// rebuilds a table on rollback and needs its own key too (`down:<table>`).
func TestArch_EveryTableHasPrimaryKey(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryTableHasPrimaryKey", checkEveryTableHasPrimaryKey)
}

// tableKey is what the migrations leave of a table's primary key.
type tableKey struct {
	name    string   // the key constraint's name ("" when the table has no key)
	columns []string // its columns
	created string   // the migration that created the table
	changed string   // the last migration that changed its key
}

var (
	schemaTableName = `([a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*)`
	pkCreateRE      = regexp.MustCompile(`(?is)CREATE TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?` + schemaTableName + `\s*\((.*?)\);`)
	pkAlterRE       = regexp.MustCompile(`(?is)ALTER TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?` + schemaTableName + `\s+(.*?);`)
	pkDropTableRE   = regexp.MustCompile(`(?is)DROP TABLE\s+(?:IF\s+EXISTS\s+)?` + schemaTableName)
	// pkActionRE reads the actions of one ALTER TABLE that touch its key, in order.
	pkActionRE = regexp.MustCompile(`(?is)DROP\s+CONSTRAINT\s+(?:IF\s+EXISTS\s+)?(\w+)` +
		`|ADD\s+(?:CONSTRAINT\s+(\w+)\s+)?PRIMARY\s+KEY\s*\(([^)]*)\)` +
		`|RENAME\s+TO\s+(\w+)` +
		`|RENAME\s+CONSTRAINT\s+(\w+)\s+TO\s+(\w+)` +
		`|RENAME\s+(?:COLUMN\s+)?(\w+)\s+TO\s+(\w+)` +
		`|DROP\s+(?:COLUMN\s+)?(?:IF\s+EXISTS\s+)?(\w+)`)
	pkTableLevelRE = regexp.MustCompile(`(?is)(?:CONSTRAINT\s+(\w+)\s+)?PRIMARY\s+KEY\s*\(([^)]*)\)`)
	pkInlineRE     = regexp.MustCompile(`(?is)(?:^|,)\s*"?(\w+)"?\s+[^,]*?\bPRIMARY\s+KEY\b`)
	pkConstraintRE = regexp.MustCompile(`(?is)CONSTRAINT\s+(\w+)\s+[^,]*?\bPRIMARY\s+KEY\b`)
)

func checkEveryTableHasPrimaryKey(t *testing.T, root, _ string) []finding {
	t.Helper()
	tables, downs := finalTableKeys(t, filepath.Join(root, "migrations"))
	var out []finding
	for table, k := range tables {
		if k.name == "" {
			out = append(out, finding{key: table, msg: "has no PRIMARY KEY once every migration has run (created in " + k.created + ", key last changed in " + k.changed + ")"})
		}
	}
	for _, d := range downs {
		if d.key.name == "" {
			out = append(out, finding{key: "down:" + d.table, msg: "is created with no PRIMARY KEY by the Down section of " + d.key.created})
		}
	}
	return out
}

// downTable is a table a Down section creates, with the key its CREATE TABLE gives it.
type downTable struct {
	table string
	key   *tableKey
}

// finalTableKeys replays the Up section of every migration in dir, in filename order, and returns each
// table that still exists with what is left of its primary key, and every table a Down section creates.
func finalTableKeys(t *testing.T, dir string) (map[string]*tableKey, []downTable) {
	t.Helper()
	entries, err := readDirSafe(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	tables := map[string]*tableKey{}
	var downs []downTable
	for _, e := range entries { // os.ReadDir sorts by name: goose's order
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		raw, err := readFileBytes(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		up, down := splitGooseUpDown(string(raw))
		replayKeys(tables, e.Name(), stripSQLComments(up))
		for _, m := range pkCreateRE.FindAllStringSubmatch(stripSQLComments(down), -1) {
			table := strings.ToLower(m[1])
			downs = append(downs, downTable{table, createdKey(table, m[2], e.Name())})
		}
	}
	return tables, downs
}

// replayKeys applies one migration's CREATE TABLE, ALTER TABLE and DROP TABLE statements, in the order they appear.
func replayKeys(tables map[string]*tableKey, file, up string) {
	type stmt struct {
		at  int
		run func()
	}
	var stmts []stmt
	for _, m := range pkCreateRE.FindAllStringSubmatchIndex(up, -1) {
		table, body := strings.ToLower(up[m[2]:m[3]]), up[m[4]:m[5]]
		stmts = append(stmts, stmt{m[0], func() { tables[table] = createdKey(table, body, file) }})
	}
	for _, m := range pkDropTableRE.FindAllStringSubmatchIndex(up, -1) {
		table := strings.ToLower(up[m[2]:m[3]])
		stmts = append(stmts, stmt{m[0], func() { delete(tables, table) }})
	}
	for _, m := range pkAlterRE.FindAllStringSubmatchIndex(up, -1) {
		table, actions := strings.ToLower(up[m[2]:m[3]]), up[m[4]:m[5]]
		stmts = append(stmts, stmt{m[0], func() { alterKey(tables, table, actions, file) }})
	}
	slices.SortFunc(stmts, func(a, b stmt) int { return a.at - b.at })
	for _, s := range stmts {
		s.run()
	}
}

// createdKey reads a CREATE TABLE body's primary key: a table-level PRIMARY KEY (…) or a column's own.
func createdKey(table, body, file string) *tableKey {
	k := &tableKey{created: file, changed: file}
	_, short, _ := strings.Cut(table, ".")
	if m := pkTableLevelRE.FindStringSubmatch(body); m != nil {
		k.name, k.columns = cmp.Or(m[1], short+"_pkey"), keyColumns(m[2])
	} else if m := pkInlineRE.FindStringSubmatch(body); m != nil {
		k.name, k.columns = short+"_pkey", []string{strings.ToLower(m[1])}
		if c := pkConstraintRE.FindStringSubmatch(body); c != nil {
			k.name = c[1]
		}
	}
	return k
}

// alterKey applies the key actions of one ALTER TABLE: a dropped key constraint or key column takes the key
// away, an added PRIMARY KEY gives one, a rename moves the table.
func alterKey(tables map[string]*tableKey, table, actions, file string) {
	k, ok := tables[table]
	if !ok {
		return // a table this replay does not know (made outside a CREATE TABLE it reads)
	}
	for _, a := range pkActionRE.FindAllStringSubmatch(actions, -1) {
		switch {
		case a[1] != "": // DROP CONSTRAINT
			if strings.EqualFold(a[1], k.name) {
				k.name, k.columns, k.changed = "", nil, file
			}
		case a[3] != "": // ADD [CONSTRAINT n] PRIMARY KEY (…)
			_, short, _ := strings.Cut(table, ".")
			k.name, k.columns, k.changed = cmp.Or(a[2], short+"_pkey"), keyColumns(a[3]), file
		case a[4] != "": // RENAME TO n
			schema, _, _ := strings.Cut(table, ".")
			delete(tables, table)
			table = schema + "." + strings.ToLower(a[4])
			tables[table] = k
		case a[5] != "": // RENAME CONSTRAINT a TO b
			if strings.EqualFold(a[5], k.name) {
				k.name = a[6]
			}
		case a[7] != "": // RENAME [COLUMN] a TO b
			if i := slices.Index(k.columns, strings.ToLower(a[7])); i >= 0 {
				k.columns[i] = strings.ToLower(a[8])
			}
		case a[9] != "": // DROP [COLUMN] c
			if k.name != "" && slices.Contains(k.columns, strings.ToLower(a[9])) {
				k.name, k.columns, k.changed = "", nil, file
			}
		}
	}
}

// keyColumns splits a key's column list.
func keyColumns(list string) []string {
	var out []string
	for c := range strings.SplitSeq(list, ",") {
		out = append(out, strings.ToLower(strings.Trim(strings.TrimSpace(c), `"`)))
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 69: TestArch_TimestampsAreTimestamptz
// ----------------------------------------------------------------------------
//
// No `timestamp` column type without `tz`. Catches `timestamp without
// time zone` — almost always a bug; per Brandur "Postgres for
// everything" canon, every timestamp is timestamptz.
func TestArch_TimestampsAreTimestamptz(t *testing.T) {
	t.Parallel()

	// Match `<column-name> timestamp` NOT followed by `tz`.
	badRE := regexp.MustCompile(`(?im)\btimestamp\s+without\s+time\s+zone\b`)
	bareRE := regexp.MustCompile(`(?im)\b(\w+)\s+timestamp(?:\s|,|\))(?:[^t]|$)`)

	type violation struct {
		file string
		col  string
	}
	var violations []violation

	for _, m := range loadMigrations(t) {
		stripped := stripSQLComments(m.text)
		// Pass 1: explicit `timestamp without time zone`.
		if badRE.MatchString(stripped) {
			violations = append(violations, violation{file: m.path, col: "<timestamp without time zone>"})
		}
		// Pass 2: bare `<col> timestamp` shape — much harder. Be conservative:
		// look for the literal substring " timestamp " (space-padded), and
		// exclude lines that include "timestamptz".
		for _, mm := range bareRE.FindAllStringSubmatch(stripped, -1) {
			col := mm[1]
			// Skip the function-arg case where the "timestamp" is a parameter
			// type to a function definition (rare).
			if strings.Contains(strings.ToLower(mm[0]), "timestamptz") {
				continue
			}
			violations = append(violations, violation{file: m.path, col: col})
		}
	}

	if len(violations) > 0 {
		t.Logf("BARE-TIMESTAMP VIOLATIONS — %d", len(violations))
		t.Logf("Per Brandur: every timestamp is timestamptz. Bare `timestamp`")
		t.Logf("is `timestamp without time zone` (a near-universal foot-gun).")
		for _, v := range violations {
			t.Errorf("%s — column %s typed bare timestamp", v.file, v.col)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 70: TestArch_MoneyColumnsAreBigint
// ----------------------------------------------------------------------------
//
// Columns whose name matches money-vocabulary (amount, price, cost,
// balance, fee, paise, charge, refund, gst_amount, tax_amount) AND
// aren't enum/text must be `bigint`. Per Stripe canon: money is
// int64 in smallest unit.
func TestArch_MoneyColumnsAreBigint(t *testing.T) {
	t.Parallel()

	moneyColRE := regexp.MustCompile(`(?im)^\s+(\w*(?:amount|price|cost|balance|fee|paise|fare|charge|refund|gst_amount|tax_amount)\w*)\s+(\w+)`)

	type violation struct {
		file string
		col  string
		typ  string
	}
	var violations []violation

	for _, m := range loadMigrations(t) {
		stripped := stripSQLComments(m.text)
		for _, mm := range moneyColRE.FindAllStringSubmatch(stripped, -1) {
			col := strings.ToLower(mm[1])
			typ := strings.ToLower(mm[2])
			// Accept bigint/int8/numeric (which we treat as policy
			// equivalent for tax rates expressed as bps).
			if typ == "bigint" || typ == "int8" || typ == "numeric" {
				continue
			}
			// Allow text-shaped enums (e.g. a column called
			// `refund_status` of type varchar — not money).
			if strings.HasSuffix(col, "_kind") || strings.HasSuffix(col, "_status") || strings.HasSuffix(col, "_type") {
				continue
			}
			violations = append(violations, violation{file: m.path, col: col, typ: typ})
		}
	}

	if len(violations) > 0 {
		t.Logf("MONEY-COLUMN-NOT-BIGINT VIOLATIONS — %d", len(violations))
		t.Logf("Per Stripe canon: money is int64 in smallest unit.")
		for _, v := range violations {
			t.Errorf("%s — column %s typed %s (expected bigint)", v.file, v.col, v.typ)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 71: TestArch_SoftDeleteColumnConsistent
// ----------------------------------------------------------------------------
//
// If a table declares `is_deleted bool`, it MUST also declare
// `deleted_at timestamptz`. The bool says WHAT; the timestamp says
// WHEN — without it, audit queries can't reconstruct the deletion
// timeline.
func TestArch_SoftDeleteColumnConsistent(t *testing.T) {
	t.Parallel()

	tableRE := regexp.MustCompile(`(?is)CREATE TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*)\s*\((.*?)\);`)

	type violation struct {
		file  string
		table string
	}
	var violations []violation

	for _, m := range loadMigrations(t) {
		for _, mm := range tableRE.FindAllStringSubmatch(m.text, -1) {
			table := mm[1]
			body := strings.ToLower(mm[2])
			hasIsDel := regexp.MustCompile(`\bis_deleted\s+bool`).MatchString(body)
			hasDelAt := regexp.MustCompile(`\bdeleted_at\b`).MatchString(body)
			if hasIsDel && !hasDelAt {
				violations = append(violations, violation{file: m.path, table: table})
			}
		}
	}

	if len(violations) > 0 {
		t.Logf("SOFT-DELETE INCONSISTENCY VIOLATIONS — %d", len(violations))
		t.Logf("Tables with is_deleted MUST also have deleted_at timestamptz.")
		for _, v := range violations {
			t.Errorf("%s — table %s has is_deleted but no deleted_at", v.file, v.table)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 72: TestArch_IndexNamingConvention
// ----------------------------------------------------------------------------
//
// Every CREATE INDEX / CREATE UNIQUE INDEX name matches `^(idx|uq)_`.
// Constraints use `^(fk|chk|uq|pk)_`. Postgres auto-generated names
// are forbidden — they break grep + migration diffs.
func TestArch_IndexNamingConvention(t *testing.T) {
	t.Parallel()

	indexRE := regexp.MustCompile(`(?im)CREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:IF\s+NOT\s+EXISTS\s+)?(\w+)`)
	idxPat := regexp.MustCompile(`^(idx|uq)_[a-z0-9_]+$`)

	type violation struct {
		file string
		name string
	}
	var violations []violation

	for _, m := range loadMigrations(t) {
		stripped := stripSQLComments(m.text)
		for _, mm := range indexRE.FindAllStringSubmatch(stripped, -1) {
			name := mm[1]
			if !idxPat.MatchString(name) {
				violations = append(violations, violation{file: m.path, name: name})
			}
		}
	}

	if len(violations) > 0 {
		t.Logf("INDEX-NAMING VIOLATIONS — %d", len(violations))
		t.Logf("Indexes use `idx_<table>_<cols>` (or `uq_<table>_<cols>` for unique).")
		for _, v := range violations {
			t.Errorf("%s — index name %q doesn't match ^(idx|uq)_", v.file, v.name)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 73: TestArch_EveryMigrationHasDownSection
// ----------------------------------------------------------------------------
//
// Every migration file contains both `-- +goose Up` AND `-- +goose Down`.
// Per ADR 0005: goose migrations are reversible (or at least declare
// the down direction explicitly, even if it's a no-op + a comment).
func TestArch_EveryMigrationHasDownSection(t *testing.T) {
	t.Parallel()

	type violation struct {
		file    string
		missing string
	}
	var violations []violation

	for _, m := range loadMigrations(t) {
		if !strings.Contains(m.text, "-- +goose Up") {
			violations = append(violations, violation{file: m.path, missing: "-- +goose Up"})
		}
		if !strings.Contains(m.text, "-- +goose Down") {
			violations = append(violations, violation{file: m.path, missing: "-- +goose Down"})
		}
	}

	if len(violations) > 0 {
		t.Logf("GOOSE-SECTION VIOLATIONS — %d", len(violations))
		t.Logf("Every migration declares `-- +goose Up` AND `-- +goose Down`.")
		for _, v := range violations {
			t.Errorf("%s — missing %s", v.file, v.missing)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 74: TestArch_MigrationFilenameFormat
// ----------------------------------------------------------------------------
//
// migrations/*.sql filenames match `^\d{14}_[a-z0-9_]+\.sql$` — the
// canonical goose UTC timestamp + snake-case label.
func TestArch_MigrationFilenameFormat(t *testing.T) {
	t.Parallel()

	pat := regexp.MustCompile(`^\d{14}_[a-z0-9_]+\.sql$`)

	type violation struct{ file string }
	var violations []violation

	entries, err := readDirSafe(migrationsDir(t))
	if err != nil {
		t.Fatalf("read migrations/: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		if !pat.MatchString(e.Name()) {
			violations = append(violations, violation{file: e.Name()})
		}
	}

	if len(violations) > 0 {
		t.Logf("MIGRATION-FILENAME VIOLATIONS — %d", len(violations))
		t.Logf("Pattern: <14-digit utc>_<snake_case>.sql")
		for _, v := range violations {
			t.Errorf("%s — doesn't match %s", v.file, pat.String())
		}
	}
}

// ----------------------------------------------------------------------------
// Test 75: TestArch_PartialUniqueIndexWithSoftDelete
// ----------------------------------------------------------------------------
//
// For tables with soft-delete, every CREATE UNIQUE INDEX on a column
// that overlaps the deletable surface includes a `WHERE NOT
// is_deleted` (or `WHERE deleted_at IS NULL`) clause. Without it,
// restoring a row collides with the active duplicate.
//
// Heuristic: per migration, if the file declares ANY `is_deleted`
// column, every CREATE UNIQUE INDEX in the same file must end with
// a WHERE clause referencing is_deleted / deleted_at.
//
// Only a migration's Up counts, and a migration whose Up DROPS the is_deleted column (ADR 0073:
// products, roles and drug schedule classes are made inactive, never deleted) leaves its table
// without a soft-delete surface, so its unique indexes are plain.
func TestArch_PartialUniqueIndexWithSoftDelete(t *testing.T) {
	t.Parallel()

	uniqueIdxRE := regexp.MustCompile(`(?is)CREATE\s+UNIQUE\s+INDEX\s+(\w+)[^;]+`)
	whereSoftDelRE := regexp.MustCompile(`(?i)WHERE\s+(NOT\s+is_deleted|deleted_at\s+IS\s+NULL|is_deleted\s*=\s*false)`)
	hasIsDeletedRE := regexp.MustCompile(`(?i)\bis_deleted\b`)
	dropsIsDeletedRE := regexp.MustCompile(`(?i)DROP\s+COLUMN\s+(IF\s+EXISTS\s+)?is_deleted\b`)

	// Index allow-list: indexes that are intentionally GLOBAL UNIQUE
	// (e.g. session-id uniqueness across all rows including deleted).
	allowList := map[string]bool{
		// Populate as encountered; empty for now.
	}

	type violation struct {
		file string
		idx  string
	}
	var violations []violation

	for _, m := range loadMigrations(t) {
		up, _, _ := strings.Cut(m.text, "-- +goose Down")
		stripped := stripSQLComments(up)
		if !hasIsDeletedRE.MatchString(stripped) || dropsIsDeletedRE.MatchString(stripped) {
			continue
		}
		for _, mm := range uniqueIdxRE.FindAllStringSubmatch(stripped, -1) {
			idxName := mm[1]
			if allowList[idxName] {
				continue
			}
			body := mm[0]
			if whereSoftDelRE.MatchString(body) {
				continue
			}
			violations = append(violations, violation{file: m.path, idx: idxName})
		}
	}

	if len(violations) > 0 {
		t.Logf("PARTIAL-UNIQUE-INDEX VIOLATIONS — %d", len(violations))
		t.Logf("Per Brandur \"Postgres unique indexes for distributed locks\" + ADR 0027:")
		t.Logf("  UNIQUE INDEXes on soft-deletable tables MUST carry a partial WHERE clause")
		t.Logf("  (`WHERE NOT is_deleted` / `WHERE deleted_at IS NULL`) so restoring a row")
		t.Logf("  doesn't collide with the still-indexed soft-deleted ghost.")
		t.Logf("  Canonical fix template lives in migrations/20260603000302_partial_unique_indexes_soft_delete.sql.")
		for _, v := range violations {
			t.Errorf("%s — unique index %q lacks `WHERE NOT is_deleted` / `WHERE deleted_at IS NULL`", v.file, v.idx)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 76: TestArch_AuditChainColumnsOnTenantTables
// ----------------------------------------------------------------------------
//
// Wave 1.5 audit-chain discipline (migration 20260507000008 + ADR 0058
// + ADR 0027). Every tenant-scoped mutable aggregate MUST carry
// `created_by_membership_id uuid` so the "who created this row" question
// is answered declaratively, not reconstructed from event streams
// (Stripe / Plaid / Salesforce shape).
//
// Predicate: walk every migrations/*.sql; for every CREATE TABLE that
// declares a `tenant_id` column, the table must EITHER declare
// `created_by_membership_id` inside the same CREATE TABLE body OR be
// extended later via `ALTER TABLE ... ADD COLUMN ... created_by_membership_id`
// in some subsequent migration.
//
// Allow-list (explicit exemptions): global aggregates, session infra,
// append-only ledgers, outbox tables, and the rolehierarchy / permission*
// family which carry semantically-equivalent audit columns under
// different names (`established_by_membership_id`, etc.). Adding to
// the allow-list requires an ADR-level justification in the PR.
func TestArch_AuditChainColumnsOnTenantTables(t *testing.T) {
	t.Parallel()

	// Tables that carry a tenant_id column but are exempt from the
	// `created_by_membership_id` requirement for documented reasons.
	// Keep grep-able + cited.
	// arch-relaxation: TestArch_AuditChainColumnsOnTenantTables | Tables with tenant_id that carry no created_by_membership_id: global and infra tables, audit sinks, permission-family tables with their own audit columns, and imports.claimed_keys, the event-fed read model of source keys with no human author (ADR 0084).
	allowList := map[string]string{
		// Global / session / infra:
		"identity.tenants":                 "global aggregate (each row IS a tenant)",
		"identity.persons":                 "global identity (NOT tenant-scoped)",
		"identity.refresh_token_families":  "session infrastructure (RFC 9700)",
		"identity.refresh_tokens":          "session infrastructure (RFC 9700)",
		"identity.auth_routing":            "cross-tenant routing table (non-RLS)",
		"identity.processed_messages":      "messaging infra (Watermill bookkeeping)",
		"common.audit_log_entry":           "audit log sink",
		"common.admin_impersonation_audit": "audit log (ADR 0045)",
		"common.command_idempotency":       "idempotency infra",
		// Permission / hierarchy family (carry their own audit columns):
		"identity.membership_permission_overrides": "permission* family (overlay state)",
		"identity.permission_requests":             "permission* family (request workflow, has approver_membership_id)",
		"identity.role_hierarchy_edges":            "rolehierarchy* family (carries established_by_membership_id)",
		// Append-only ledgers / event-stream aggregates:
		"inventory.stock_movements":   "event-stream aggregate (carries actor_membership_id)",
		"inventory.alert_emissions":   "system-emitted dedup ledger — no human author; subject_id+kind+day PK",
		"platform.verification_calls": "append-only ledger (carries logged_by_membership_id)",
		"crm.call_logs":               "append-only call audit (carries logged_by_membership_id) per ADR 0060",
		"crm.assignment_history":      "append-only assignment audit (carries assigned_by_membership_id) per ADR 0060",
		// ADR 0076 L12: the people-side twin of crm.assignment_history; the row IS the audit of who changed the link.
		"identity.reporting_line_history": "append-only reporting-line audit (carries changed_by_membership_id, or act_operator_id for platform staff) per ADR 0076 L12",
		// G4 fix wave (I-3, I-7): the twins of crm.assignment_history for tasks and reminders, and the Tasks-side lead watermark.
		"tasks.work_item_assignment_history": "append-only reassignment audit (carries assigned_by_membership_id) per ADR 0076 A1",
		"crm.reminder_assignment_history":    "append-only reminder-move audit (carries assigned_by_membership_id) per ADR 0076 W7",
		"tasks.lead_owner":                   "system watermark of applied lead-assigned events (no author; the lead's own history names the actor)",
		// Platform globals:
		"platform.platform_leads":       "marketplace global (carries verified_by_membership_id + sold_to_membership_id)",
		"platform.lead_credits":         "retired by migration 20261226010001 (the lead account replaces it); its creating migrations stay on main",
		"platform.lead_accounts":        "per-company account created by the registration event (no human author); staff entitlement changes carry entitlement_set_by_person_id and the audit log",
		"platform.lead_account_entries": "append-only ledger written by the purchase saga (the purchase is the author)",
		"crm.lead_purchase_links":       "append-only link written by the purchase ingest (the purchase is the author; the lead it joins carries the actor)",
		"crm.distribution_rules":        "one versioned row per company; the author of every version is updated_by_membership_id and the audit log",
		"crm.distribution_picks":        "append-only log of what the rules decided for a lead (system-made; the rules' author is on crm.distribution_rules)",
		"platform.unverified_contacts":  "platform-only Lead Agent queue (already carries created_by_membership_id NOT NULL)",
		// Orders append-only ledgers (ADR 0063) — carry actor columns under
		// document-specific names; orders.orders + orders.quotations carry
		// created_by_membership_id directly and are NOT exempt.
		"orders.invoices":     "append-only tax invoice (carries issued_by_membership_id) per BRD §A-014",
		"orders.credit_notes": "append-only reversal (carries issued_by_membership_id) per BRD §A-014",
		"orders.payments":     "append-only receipts ledger (carries recorded_by_membership_id) per BRD §6.4",
		// companysettings (ADR 0070): one versioned row per tenant, written by the
		// system at tenant registration and then by an actor; the actor of EVERY
		// version is recorded in the append-only history. gst_rates carries
		// created_by_membership_id directly and is NOT exempt.
		"inventory.policy_replica":         "event-fed projection of the company policy (ADR 0070); no human author, the actor is in companysettings.policy_history",
		"inventory.product_stock_facts":    "event-fed projection recomputed from inventory.batches by subscribers; no human author, the batch and movement writes carry the actor",
		"orders.policy_replica":            "event-fed projection of the company policy (ADR 0070); no human author, the actor is in companysettings.policy_history",
		"purchase.policy_replica":          "event-fed projection of the company policy (ADR 0070 D6, addendum G4); no human author, the actor is in companysettings.policy_history",
		"companysettings.commerce_policy":  "versioned singleton per tenant (carries updated_by_membership_id; every version's actor is in policy_history)",
		"companysettings.policy_history":   "append-only version ledger (carries actor_membership_id) per ADR 0070",
		"orders.invoice_number_sequences":  "gapless counter infra — no human author; (tenant, fy, kind) PK (ADR 0063 §3)",
		"orders.document_number_sequences": "gap-free QT-/SO- counter infra — no human author; (tenant, kind) PK (LB-8)",
		// imports (ADR 0080): an event-fed read model and its dedup ledger, written only by the chunk-event
		// subscriber; the line carries its author as actor_membership_id (or operator_person_id for staff).
		"imports.import_log":    "event-fed import log (carries actor_membership_id, or operator_person_id for platform staff) per ADR 0080",
		"imports.import_chunks": "system-written dedup ledger — no human author; chunk_id PK (ADR 0080)",
		// The inbox projection (design 2026-12-12 §4.2.3): the keys the records carry, applied from the chunk events.
		"imports.claimed_keys": "event-fed read model of the keys the records carry — no human author; (tenant, kind, source_key) PK (conformance design 2026-12-12 §4.2.3)",
	}

	// Match CREATE TABLE <schema>.<name> ( ... ); for any schema.
	tableRE := regexp.MustCompile(`(?is)CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*)\s*\((.*?)\);`)
	// Match `tenant_id` declared as a column inside the CREATE TABLE body.
	hasTenantColRE := regexp.MustCompile(`(?im)^\s*tenant_id\s+uuid\b`)
	// Match `created_by_membership_id` inside the CREATE TABLE body.
	hasCreatedByInBody := regexp.MustCompile(`(?im)\bcreated_by_membership_id\b`)
	// Match an ALTER TABLE ... ADD COLUMN ... created_by_membership_id ...
	// targeting the given <schema>.<table>. We build the regex per-table
	// so we can prove the column lands on this specific table.
	alterAddCol := func(qualified string) *regexp.Regexp {
		return regexp.MustCompile(`(?is)ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?` +
			regexp.QuoteMeta(qualified) +
			`\s+ADD\s+COLUMN\s+(?:IF\s+NOT\s+EXISTS\s+)?created_by_membership_id\b`)
	}

	migs := loadMigrations(t)

	// Self-check: an allowlist entry for a table the migrations never create
	// exempts nothing — it just hides the day the table is renamed. Prove each
	// key names a table some migration actually creates.
	createdTables := map[string]bool{}
	for _, m := range migs {
		for _, mm := range tableRE.FindAllStringSubmatch(stripSQLComments(m.text), -1) {
			createdTables[strings.ToLower(mm[1])] = true
		}
	}
	var staleTables []string
	for tbl := range allowList {
		if !createdTables[tbl] {
			staleTables = append(staleTables, tbl)
		}
	}
	if len(staleTables) > 0 {
		slices.Sort(staleTables)
		t.Errorf("TestArch_AuditChainColumnsOnTenantTables: %d allowlist table(s) no migration creates — they exempt nothing; remove them or correct the name:", len(staleTables))
		for _, s := range staleTables {
			t.Logf("  %s — no CREATE TABLE in migrations/", s)
		}
	}

	type violation struct {
		file  string
		table string
	}
	var violations []violation

	for _, m := range migs {
		stripped := stripSQLComments(m.text)
		for _, mm := range tableRE.FindAllStringSubmatch(stripped, -1) {
			table := strings.ToLower(mm[1])
			body := mm[2]
			if !hasTenantColRE.MatchString(body) {
				continue
			}
			if _, exempt := allowList[table]; exempt {
				continue
			}
			if hasCreatedByInBody.MatchString(body) {
				continue
			}
			// Search every migration (including ones earlier than `m`,
			// since CI re-applies the full stack) for an ALTER TABLE that
			// adds the column to this specific table.
			found := false
			altRE := alterAddCol(table)
			for _, other := range migs {
				if altRE.MatchString(stripSQLComments(other.text)) {
					found = true
					break
				}
			}
			if !found {
				violations = append(violations, violation{file: m.path, table: table})
			}
		}
	}

	if len(violations) > 0 {
		t.Logf("AUDIT-CHAIN COLUMN VIOLATIONS — %d", len(violations))
		t.Logf("Per Wave 1.5 (migration 20260507000008) + ADR 0027 + ADR 0058:")
		t.Logf("  Every tenant-scoped mutable aggregate MUST carry")
		t.Logf("  `created_by_membership_id uuid` so authorship is part of row state.")
		t.Logf("  Add the column via a goose migration in the migrations/ tree,")
		t.Logf("  or — if the table is genuinely exempt — extend the allowList in")
		t.Logf("  this test with a one-line rationale citing the ADR / pattern.")
		for _, v := range violations {
			t.Errorf("%s — table %s lacks created_by_membership_id (no CREATE TABLE column + no later ALTER TABLE ADD COLUMN)", v.file, v.table)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 77: TestArch_SqlcQueriesParameterized
// ----------------------------------------------------------------------------
//
// .sql files under internal/<mod>/adapters/sql/ contain no `${...}`
// interpolation (Go template syntax leaked into SQL). Every dynamic
// value goes through a sqlc parameter ($1, $2, ...).
func TestArch_SqlcQueriesParameterized(t *testing.T) {
	t.Parallel()

	templateRE := regexp.MustCompile(`\$\{[^}]+\}`)

	type violation struct {
		file string
		hit  string
	}
	var violations []violation

	for _, mod := range modulesUnderInternal(t) {
		sqlDir := filepath.Join(internalDir(t), mod, "adapters", "sql")
		walkFilesByExt(t, sqlDir, ".sql", func(path string, src []byte) {
			for _, m := range templateRE.FindAllString(string(src), -1) {
				violations = append(violations, violation{file: path, hit: m})
			}
		})
	}

	if len(violations) > 0 {
		t.Logf("SQL TEMPLATE-INTERPOLATION VIOLATIONS — %d", len(violations))
		t.Logf("sqlc queries use $1, $2, ... — never Go-template ${...}.")
		for _, v := range violations {
			t.Errorf("%s — %s", v.file, v.hit)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 78: TestArch_NoDropTableWithoutADRRef
// ----------------------------------------------------------------------------
//
// Any DROP TABLE in a migration must appear in a file whose comments
// reference an ADR # (`ADR 0XXX`). Schema removals carry blast radius —
// requiring an ADR reference forces the discussion.
func TestArch_NoDropTableWithoutADRRef(t *testing.T) {
	t.Parallel()

	dropRE := regexp.MustCompile(`(?i)\bDROP\s+TABLE\b`)
	adrRE := regexp.MustCompile(`ADR\s*\d{4}`)

	type violation struct{ file string }
	var violations []violation

	for _, m := range loadMigrations(t) {
		// DROP TABLE inside `-- +goose Down` is a rollback declaration
		// (not a destructive UP migration). We only flag DROPs in the
		// UP section.
		upSection := m.text
		if idx := strings.Index(m.text, "-- +goose Down"); idx >= 0 {
			upSection = m.text[:idx]
		}
		if !dropRE.MatchString(upSection) {
			continue
		}
		if adrRE.MatchString(m.text) {
			continue
		}
		violations = append(violations, violation{file: m.path})
	}

	if len(violations) > 0 {
		t.Logf("DROP TABLE WITHOUT ADR REFERENCE VIOLATIONS — %d", len(violations))
		t.Logf("Schema removals need an ADR # in a comment somewhere in the migration.")
		for _, v := range violations {
			t.Errorf("%s — DROP TABLE without ADR reference", v.file)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 79: TestArch_PgTrgmExtensionDeclared
// ----------------------------------------------------------------------------
//
// If any migration creates a GIN index using gin_trgm_ops, an earlier
// migration must declare `CREATE EXTENSION IF NOT EXISTS pg_trgm`.
// Per ADR 0040.
func TestArch_PgTrgmExtensionDeclared(t *testing.T) {
	t.Parallel()

	migs := loadMigrations(t)

	usesTrgm := false
	declaresTrgm := false
	for _, m := range migs {
		if strings.Contains(strings.ToLower(m.text), "gin_trgm_ops") {
			usesTrgm = true
		}
		if regexp.MustCompile(`(?i)CREATE\s+EXTENSION\s+(IF\s+NOT\s+EXISTS\s+)?pg_trgm`).MatchString(m.text) {
			declaresTrgm = true
		}
	}

	if usesTrgm && !declaresTrgm {
		t.Errorf("migrations use gin_trgm_ops but no CREATE EXTENSION pg_trgm is declared")
	}
}

// ----------------------------------------------------------------------------
// Test 80: TestArch_NoTextWhereVarcharSufficient
// ----------------------------------------------------------------------------
//
// Columns whose names end in `_code` / `_slug` / `_kind` must be
// `varchar(N)` not bare `text`. The bounded type enforces a
// length-limit invariant at the DB layer.
func TestArch_NoTextWhereVarcharSufficient(t *testing.T) {
	t.Parallel()

	// Match `<col-name> text` shape where the col ends in _code|_slug|_kind.
	badRE := regexp.MustCompile(`(?im)\b(\w+(?:_code|_slug|_kind))\s+text\b`)

	// Columns where the bounded length isn't tightly knowable + `text`
	// is preferred (Postgres docs note `varchar(N)` vs `text` has zero
	// perf difference; the bound is purely for invariant enforcement).
	// arch-relaxation: TestArch_NoTextWhereVarcharSufficient | Columns whose bounded length is not tightly knowable; Postgres documents text and varchar(n) as equal in performance.
	allowedColumns := map[string]bool{
		"hsn_code":                 true, // Indian HSN codes: 4/6/8 digits but format is flexible
		"outcome_code":             true, // free-form call outcome label (e.g. "called_no_answer")
		"admin_address_state_code": true, // ISO 3166-2 state code (2-3 chars) but stored from form input
	}

	type violation struct {
		file string
		col  string
	}
	var violations []violation

	for _, m := range loadMigrations(t) {
		stripped := stripSQLComments(m.text)
		for _, mm := range badRE.FindAllStringSubmatch(stripped, -1) {
			col := strings.ToLower(mm[1])
			if allowedColumns[col] {
				continue
			}
			violations = append(violations, violation{file: m.path, col: col})
		}
	}

	if len(violations) > 0 {
		t.Logf("TEXT-FOR-BOUNDED-COLUMN VIOLATIONS — %d", len(violations))
		t.Logf("Columns ending _code/_slug/_kind are bounded — use varchar(N).")
		for _, v := range violations {
			t.Errorf("%s — column %s typed bare text", v.file, v.col)
		}
	}
}

// ============================================================================
// Principle B: goose-migration discipline (6 tests added per the comprehensive
// catalog brief).
//
// goose's idioms are subtle and easy to violate silently — multi-statement
// DDL needs `+goose StatementBegin/End`, nested transactions break the
// implicit migration tx, and destructive ops (DROP COLUMN / DROP CONSTRAINT)
// without an ADR reference are accident-class events.
// ============================================================================

// ----------------------------------------------------------------------------
// B1: TestArch_MigrationUsesStatementBegin
// ----------------------------------------------------------------------------
//
// goose runs each top-level statement separately unless wrapped in
// `+goose StatementBegin / +goose StatementEnd`. Multi-statement DDL
// blocks (DO $$ ... $$, CREATE FUNCTION ... LANGUAGE plpgsql AS $$
// ... $$;) MUST use the wrapper or goose splits them on the first
// semicolon and the migration explodes.
//
// Predicate: every `DO $$` or `LANGUAGE plpgsql` block in any migration
// must be preceded within 5 lines by `-- +goose StatementBegin`.
func TestArch_MigrationUsesStatementBegin(t *testing.T) {
	t.Parallel()

	type violation struct {
		file string
		line int
	}
	var violations []violation

	for _, m := range loadMigrations(t) {
		lines := strings.Split(m.text, "\n")
		// Walk the file once tracking the most-recent StatementBegin /
		// StatementEnd. A multi-statement DDL site (DO $$ /
		// LANGUAGE plpgsql) is in a wrapped block iff the most recent
		// marker BEFORE that line is a Begin (not an End).
		inBlock := false
		for i, ln := range lines {
			if strings.Contains(ln, "+goose StatementBegin") {
				inBlock = true
				continue
			}
			if strings.Contains(ln, "+goose StatementEnd") {
				inBlock = false
				continue
			}
			lower := strings.ToLower(ln)
			needsWrap := strings.Contains(lower, "do $$") ||
				strings.Contains(lower, "language plpgsql")
			if !needsWrap {
				continue
			}
			if !inBlock {
				violations = append(violations, violation{file: m.path, line: i + 1})
			}
		}
	}
	if len(violations) > 0 {
		for _, v := range violations {
			t.Errorf("%s:%d — multi-statement DDL missing +goose StatementBegin/End wrapper",
				filepath.Base(v.file), v.line)
		}
	}
}

// ----------------------------------------------------------------------------
// B2: TestArch_NoNestedTransactionsInMigrations
// ----------------------------------------------------------------------------
//
// goose wraps each migration in an implicit transaction (unless
// `-- +goose NO TRANSACTION` is declared). Explicit BEGIN / COMMIT
// inside a migration body breaks the implicit tx and produces
// surprising partial-apply behaviour.
//
// Allow-list: the literal token `BEGIN` may appear inside `EXCEPTION
// WHEN ... THEN BEGIN ... END` blocks (PL/pgSQL exception handlers)
// or `START TRANSACTION` — but bare `BEGIN;` on its own line is
// banned.
func TestArch_NoNestedTransactionsInMigrations(t *testing.T) {
	t.Parallel()

	// Bare BEGIN; on its own line (any leading whitespace). Excludes
	// inline BEGIN inside DO blocks where it's PL/pgSQL syntax.
	bareBeginRE := regexp.MustCompile(`(?im)^\s*BEGIN\s*;\s*$`)
	bareCommitRE := regexp.MustCompile(`(?im)^\s*COMMIT\s*;\s*$`)

	var violations []string
	for _, m := range loadMigrations(t) {
		body := stripSQLComments(m.text)
		if bareBeginRE.MatchString(body) || bareCommitRE.MatchString(body) {
			violations = append(violations, filepath.Base(m.path))
		}
	}
	if len(violations) > 0 {
		t.Fatalf("migration declares explicit BEGIN/COMMIT — goose already wraps in tx (ADR 0005):\n  %s",
			strings.Join(violations, "\n  "))
	}
}

// ----------------------------------------------------------------------------
// B3: TestArch_NoDropColumnWithoutADRRef
// ----------------------------------------------------------------------------
//
// DROP COLUMN is destructive + irreversible against production data.
// Every occurrence MUST reference the ADR justifying the removal
// (Brandur "schema changes" canon — a paper trail is non-optional).
//
// Looks for an `ADR-NNNN` token in the same migration file as any
// `DROP COLUMN` (case-insensitive). Only `-- +goose Up` block
// occurrences are flagged; Down sections legitimately drop the
// columns the Up section added.
func TestArch_NoDropColumnWithoutADRRef(t *testing.T) {
	t.Parallel()

	dropRE := regexp.MustCompile(`(?i)DROP\s+COLUMN`)
	adrRE := regexp.MustCompile(`(?i)ADR[\s-]?\d{3,4}`)

	var violations []string
	for _, m := range loadMigrations(t) {
		up, _ := splitGooseUpDown(m.text)
		stripped := stripSQLComments(up)
		if !dropRE.MatchString(stripped) {
			continue
		}
		// ADR ref check uses the whole file body (header comment is
		// the canonical place to cite).
		if !adrRE.MatchString(m.text) {
			violations = append(violations, filepath.Base(m.path))
		}
	}
	if len(violations) > 0 {
		t.Fatalf("DROP COLUMN without ADR reference (paper-trail required):\n  %s",
			strings.Join(violations, "\n  "))
	}
}

// ----------------------------------------------------------------------------
// B4: TestArch_NoDropConstraintWithoutADRRef
// ----------------------------------------------------------------------------
//
// Same canon as B3 but for DROP CONSTRAINT: removing FKs / unique
// indexes / check constraints is invariant-breaking — must cite ADR.
func TestArch_NoDropConstraintWithoutADRRef(t *testing.T) {
	t.Parallel()

	dropRE := regexp.MustCompile(`(?i)DROP\s+CONSTRAINT`)
	adrRE := regexp.MustCompile(`(?i)ADR[\s-]?\d{3,4}`)

	var violations []string
	for _, m := range loadMigrations(t) {
		up, _ := splitGooseUpDown(m.text)
		stripped := stripSQLComments(up)
		if !dropRE.MatchString(stripped) {
			continue
		}
		if !adrRE.MatchString(m.text) {
			violations = append(violations, filepath.Base(m.path))
		}
	}
	if len(violations) > 0 {
		t.Fatalf("DROP CONSTRAINT without ADR reference (paper-trail required):\n  %s",
			strings.Join(violations, "\n  "))
	}
}

// ----------------------------------------------------------------------------
// B5: TestArch_DataLiftHasRollbackPath
// ----------------------------------------------------------------------------
//
// Migrations that perform a data-lift in the Up section (INSERT INTO
// new_table SELECT ... FROM old_table) MUST have a corresponding
// reversal in the Down section. If we revert the schema, the data
// has to come back too — otherwise rollback is silent data loss.
//
// Heuristic: Up contains `INSERT INTO ... SELECT ... FROM` AND Down
// contains neither `INSERT INTO` nor an explicit
// `-- arch-test:data-lift-irreversible <reason>` opt-out.
func TestArch_DataLiftHasRollbackPath(t *testing.T) {
	t.Parallel()

	liftRE := regexp.MustCompile(`(?is)INSERT\s+INTO\s+\S+\s*\([^)]*\)\s*SELECT`)

	var violations []string
	for _, m := range loadMigrations(t) {
		up, down := splitGooseUpDown(m.text)
		upBody := stripSQLComments(up)
		if !liftRE.MatchString(upBody) {
			continue
		}
		if strings.Contains(m.text, "arch-test:data-lift-irreversible") {
			continue
		}
		downBody := stripSQLComments(down)
		if !strings.Contains(strings.ToUpper(downBody), "INSERT INTO") &&
			!strings.Contains(strings.ToUpper(downBody), "UPDATE ") {
			violations = append(violations, filepath.Base(m.path))
		}
	}
	if len(violations) > 0 {
		t.Fatalf("migration data-lift has no rollback path in Down section (silent data loss on revert):\n  %s",
			strings.Join(violations, "\n  "))
	}
}

// ----------------------------------------------------------------------------
// B6: TestArch_ConcurrentIndexOnHotTables
// ----------------------------------------------------------------------------
//
// Tables tagged `-- arch-test:hot-table` (high-write tables where a
// CREATE INDEX would lock-out writes) must use `CREATE INDEX
// CONCURRENTLY`. Brandur "Postgres for everything" canon — for any
// table large enough to matter, concurrent is the default.
//
// Predicate: every CREATE INDEX in a migration that ALSO creates a
// table carrying the `-- arch-test:hot-table` marker must use
// CONCURRENTLY.
func TestArch_ConcurrentIndexOnHotTables(t *testing.T) {
	t.Parallel()

	migs := migrationSources(loadMigrations(t))
	hot := hotTablesOf(migs)

	if len(hot) == 0 {
		// No hot-table markers in the codebase yet — test is satisfied
		// vacuously. The presence of the test is the institutional
		// lever: as soon as one CRM lead-table gets the marker the
		// gate is live.
		return
	}

	bad := hotIndexViolations(migs, hot)
	if len(bad) > 0 {
		t.Fatalf("CREATE INDEX on hot-table missing CONCURRENTLY (would lock writers):\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// splitGooseUpDown splits a goose migration body into Up + Down
// halves at the `-- +goose Down` marker. Returns (up, down).
func splitGooseUpDown(body string) (string, string) {
	downRE := regexp.MustCompile(`(?im)^\s*--\s*\+goose\s+Down\s*$`)
	loc := downRE.FindStringIndex(body)
	if loc == nil {
		return body, ""
	}
	return body[:loc[0]], body[loc[0]:]
}
