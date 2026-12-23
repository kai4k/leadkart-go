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
	"fmt"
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
	return loadMigrationsIn(t, migrationsDir(t))
}

// migrationKey is a migration's gate key: "migrations/<file>", whatever root the gate reads.
func migrationKey(path string) string { return "migrations/" + filepath.Base(path) }

// loadMigrationsIn returns (filename, content) for every *.sql directly in dir.
func loadMigrationsIn(t *testing.T, dir string) []struct {
	path string
	text string
} {
	t.Helper()
	type entry struct {
		path string
		text string
	}
	var out []entry
	entries, err := readDirSafe(dir)
	if err != nil {
		t.Fatalf("read migrations/: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		path := filepath.Join(dir, e.Name())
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
	runGate(t, "TestArch_OutboxTableSchema", checkOutboxTableSchema)
}

func checkOutboxTableSchema(t *testing.T, root, _ string) []finding {
	t.Helper()
	tableRE := regexp.MustCompile(`(?is)CREATE TABLE\s+(\w+)\.outbox\s*\((.*?)\);`)
	required := []string{"offset", "uuid", "payload", "metadata", "acked", "created_at"}

	type outboxTable struct {
		file   string
		schema string
		body   string
	}
	var found []outboxTable
	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
		for _, mm := range tableRE.FindAllStringSubmatch(m.text, -1) {
			found = append(found, outboxTable{file: m.path, schema: mm[1], body: strings.ToLower(mm[2])})
		}
	}

	if len(found) == 0 {
		return []finding{{key: "migrations", msg: "no CREATE TABLE *.outbox found; expected exactly one (common.outbox per ADR 0064)"}}
	}
	var out []finding
	for _, o := range found {
		key := migrationKey(o.file) + ":" + o.schema + ".outbox"
		if o.schema != "common" {
			out = append(out, finding{key: key, msg: "per-module " + o.schema + ".outbox is forbidden; ADR 0064 mandates ONE shared common.outbox relay"})
			continue
		}
		var missing []string
		for _, col := range required {
			if !regexp.MustCompile(`(?m)\b` + col + `\b`).MatchString(o.body) {
				missing = append(missing, col)
			}
		}
		if len(missing) > 0 {
			out = append(out, finding{key: key, msg: "common.outbox missing watermill-sql queue columns: " + strings.Join(missing, ", ") + " (need " + strings.Join(required, ", ") + ")"})
		}
	}
	return out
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
	runGate(t, "TestArch_NoCrossSchemaJoins", checkNoCrossSchemaJoins)
}

func checkNoCrossSchemaJoins(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	fromRE := regexp.MustCompile(`(?i)\bFROM\s+([a-zA-Z_][a-zA-Z0-9_]*)\.[a-zA-Z_][a-zA-Z0-9_]*`)
	joinRE := regexp.MustCompile(`(?i)\bJOIN\s+([a-zA-Z_][a-zA-Z0-9_]*)\.[a-zA-Z_][a-zA-Z0-9_]*`)

	// A schema is another module's private schema exactly when a module directory carries its name;
	// common, shared, app, public and the Postgres catalogs belong to no module, so no list is needed.
	mods := fxaModules(root)
	isModuleSchema := func(schema string) bool { return slices.Contains(mods, schema) }

	type violation struct {
		file   string
		schema string
		clause string
	}
	var violations []violation

	for _, mod := range mods {
		sqlDir := filepath.Join(filepath.Join(root, "internal"), mod, "adapters", "sql")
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
				if schema != mod && isModuleSchema(schema) {
					violations = append(violations, violation{file: path, schema: m[1], clause: "FROM"})
				}
			}
			for _, m := range joinRE.FindAllStringSubmatch(s, -1) {
				schema := strings.ToLower(m[1])
				if schema != mod && isModuleSchema(schema) {
					violations = append(violations, violation{file: path, schema: m[1], clause: "JOIN"})
				}
			}
		}
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file) + ":" + v.schema, msg: fmt.Sprintf("%s — %s clause references schema %q", v.file, v.clause, v.schema)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 67b: TestArch_NoCrossSchemaForeignKeys
// ----------------------------------------------------------------------------
//
// Each module's schema is treated as a separate database (owner decision
// 2026-12-15; ADR 0001, ADR 0086). A foreign key cannot span databases, so no
// migration may add a REFERENCES from one module's table to another module's.
// The other module's id stays a plain column, kept consistent by events.
// A reference a later migration drops (DROP CONSTRAINT <table>_<column>_fkey) no longer counts.
func TestArch_NoCrossSchemaForeignKeys(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoCrossSchemaForeignKeys", checkNoCrossSchemaForeignKeys)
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

var fkDropRE = regexp.MustCompile(`(?is)^\s*ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?"?([a-z_][a-z0-9_]*)"?\."?([a-z_][a-z0-9_]*)"?\s+DROP\s+CONSTRAINT\s+(?:IF\s+EXISTS\s+)?"?([a-z_][a-z0-9_]*)"?`)

// droppedFKTables returns "schema.table:constraint" for every DROP CONSTRAINT in the Up section of one migration.
func droppedFKTables(migration string) []string {
	up, _ := splitGooseUpDown(migration)
	var out []string
	for stmt := range strings.SplitSeq(stripSQLComments(up), ";") {
		if m := fkDropRE.FindStringSubmatch(stmt); m != nil {
			out = append(out, strings.ToLower(m[1]+"."+m[2]+":"+m[3]))
		}
	}
	return out
}

// checkNoCrossSchemaForeignKeys reports a cross-schema foreign key still live after every migration ran.
// A later migration ends one by dropping the default-named constraint (<table>_<column>_fkey).
func checkNoCrossSchemaForeignKeys(t *testing.T, root, _ string) []finding {
	t.Helper()
	dir := filepath.Join(root, "migrations")
	entries, err := readDirSafe(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	type declared struct{ key, srcTable string }
	var live []declared
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		raw, err := readFileBytes(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		for _, pair := range crossSchemaFKs(string(raw)) {
			src, _, _ := strings.Cut(pair, "->")
			live = append(live, declared{key: "migrations/" + e.Name() + ":" + pair, srcTable: src})
		}
		for _, d := range droppedFKTables(string(raw)) {
			table, name, _ := strings.Cut(d, ":")
			live = slices.DeleteFunc(live, func(x declared) bool {
				return x.srcTable == table && strings.HasPrefix(name, table[strings.Index(table, ".")+1:]+"_") && strings.HasSuffix(name, "_fkey")
			})
		}
	}
	var out []finding
	for _, x := range live {
		out = append(out, finding{key: x.key, msg: "a foreign key across module schemas. Each schema is a separate database (ADR 0001, ADR 0086): keep the other module's id as a plain column and follow it by events"})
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
	runGate(t, "TestArch_TimestampsAreTimestamptz", checkTimestampsAreTimestamptz)
}

func checkTimestampsAreTimestamptz(t *testing.T, root, _ string) []finding {
	t.Helper()
	// Match `<column-name> timestamp` NOT followed by `tz`.
	badRE := regexp.MustCompile(`(?im)\btimestamp\s+without\s+time\s+zone\b`)
	bareRE := regexp.MustCompile(`(?im)\b(\w+)\s+timestamp(?:\s|,|\))(?:[^t]|$)`)

	var out []finding
	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
		stripped := stripSQLComments(m.text)
		// Pass 1: explicit `timestamp without time zone`.
		if badRE.MatchString(stripped) {
			out = append(out, finding{key: migrationKey(m.path) + ":timestamp-without-time-zone", msg: "typed timestamp without time zone; every timestamp is timestamptz"})
		}
		// Pass 2: bare `<col> timestamp` shape. Conservative: skip anything that reads timestamptz.
		for _, mm := range bareRE.FindAllStringSubmatch(stripped, -1) {
			if strings.Contains(strings.ToLower(mm[0]), "timestamptz") {
				continue
			}
			out = append(out, finding{key: migrationKey(m.path) + ":" + mm[1], msg: "column " + mm[1] + " typed bare timestamp; every timestamp is timestamptz"})
		}
	}
	return out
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
	runGate(t, "TestArch_MoneyColumnsAreBigint", checkMoneyColumnsAreBigint)
}

func checkMoneyColumnsAreBigint(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	moneyColRE := regexp.MustCompile(`(?im)^\s+(\w*(?:amount|price|cost|balance|fee|paise|fare|charge|refund|gst_amount|tax_amount)\w*)\s+(\w+)`)

	type violation struct {
		file string
		col  string
		typ  string
	}
	var violations []violation

	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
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

	for _, v := range violations {
		out = append(out, finding{key: migrationKey(v.file) + ":" + v.col, msg: fmt.Sprintf("%s — column %s typed %s (expected bigint)", v.file, v.col, v.typ)})
	}
	return out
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
	runGate(t, "TestArch_SoftDeleteColumnConsistent", checkSoftDeleteColumnConsistent)
}

func checkSoftDeleteColumnConsistent(t *testing.T, root, _ string) []finding {
	t.Helper()
	tableRE := regexp.MustCompile(`(?is)CREATE TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*)\s*\((.*?)\);`)
	var out []finding
	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
		for _, mm := range tableRE.FindAllStringSubmatch(m.text, -1) {
			body := strings.ToLower(mm[2])
			hasIsDel := regexp.MustCompile(`\bis_deleted\s+bool`).MatchString(body)
			hasDelAt := regexp.MustCompile(`\bdeleted_at\b`).MatchString(body)
			if hasIsDel && !hasDelAt {
				out = append(out, finding{key: migrationKey(m.path) + ":" + mm[1], msg: "table " + mm[1] + " has is_deleted but no deleted_at"})
			}
		}
	}
	return out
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
	runGate(t, "TestArch_IndexNamingConvention", checkIndexNamingConvention)
}

func checkIndexNamingConvention(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	indexRE := regexp.MustCompile(`(?im)CREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:IF\s+NOT\s+EXISTS\s+)?(\w+)`)
	idxPat := regexp.MustCompile(`^(idx|uq)_[a-z0-9_]+$`)

	type violation struct {
		file string
		name string
	}
	var violations []violation

	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
		stripped := stripSQLComments(m.text)
		for _, mm := range indexRE.FindAllStringSubmatch(stripped, -1) {
			name := mm[1]
			if !idxPat.MatchString(name) {
				violations = append(violations, violation{file: m.path, name: name})
			}
		}
	}

	for _, v := range violations {
		out = append(out, finding{key: migrationKey(v.file) + ":" + v.name, msg: fmt.Sprintf("%s — index name %q doesn't match ^(idx|uq)_", v.file, v.name)})
	}
	return out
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
	runGate(t, "TestArch_EveryMigrationHasDownSection", checkEveryMigrationHasDownSection)
}

func checkEveryMigrationHasDownSection(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file    string
		missing string
	}
	var violations []violation

	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
		if !strings.Contains(m.text, "-- +goose Up") {
			violations = append(violations, violation{file: m.path, missing: "-- +goose Up"})
		}
		if !strings.Contains(m.text, "-- +goose Down") {
			violations = append(violations, violation{file: m.path, missing: "-- +goose Down"})
		}
	}

	for _, v := range violations {
		out = append(out, finding{key: migrationKey(v.file) + ":" + v.missing, msg: fmt.Sprintf("%s — missing %s", v.file, v.missing)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 74: TestArch_MigrationFilenameFormat
// ----------------------------------------------------------------------------
//
// migrations/*.sql filenames match `^\d{14}_[a-z0-9_]+\.sql$` — the
// canonical goose UTC timestamp + snake-case label.
func TestArch_MigrationFilenameFormat(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_MigrationFilenameFormat", checkMigrationFilenameFormat)
}

func checkMigrationFilenameFormat(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	pat := regexp.MustCompile(`^\d{14}_[a-z0-9_]+\.sql$`)

	type violation struct{ file string }
	var violations []violation

	entries, err := readDirSafe(filepath.Join(root, "migrations"))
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

	for _, v := range violations {
		out = append(out, finding{key: "migrations/" + v.file, msg: fmt.Sprintf("%s — doesn't match %s", v.file, pat.String())})
	}
	return out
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
	runGate(t, "TestArch_PartialUniqueIndexWithSoftDelete", checkPartialUniqueIndexWithSoftDelete)
}

func checkPartialUniqueIndexWithSoftDelete(t *testing.T, root, _ string) []finding {
	t.Helper()
	uniqueIdxRE := regexp.MustCompile(`(?is)CREATE\s+UNIQUE\s+INDEX\s+(\w+)[^;]+`)
	whereSoftDelRE := regexp.MustCompile(`(?i)WHERE\s+(NOT\s+is_deleted|deleted_at\s+IS\s+NULL|is_deleted\s*=\s*false)`)
	hasIsDeletedRE := regexp.MustCompile(`(?i)\bis_deleted\b`)
	dropsIsDeletedRE := regexp.MustCompile(`(?i)DROP\s+COLUMN\s+(IF\s+EXISTS\s+)?is_deleted\b`)

	// Index allow-list: indexes that are intentionally GLOBAL UNIQUE
	// (e.g. session-id uniqueness across all rows including deleted).
	allowList := map[string]bool{
		// Populate as encountered; empty for now.
	}

	var out []finding
	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
		up, _, _ := strings.Cut(m.text, "-- +goose Down")
		stripped := stripSQLComments(up)
		if !hasIsDeletedRE.MatchString(stripped) || dropsIsDeletedRE.MatchString(stripped) {
			continue
		}
		for _, mm := range uniqueIdxRE.FindAllStringSubmatch(stripped, -1) {
			idxName := mm[1]
			if allowList[idxName] || whereSoftDelRE.MatchString(mm[0]) {
				continue
			}
			out = append(out, finding{key: migrationKey(m.path) + ":" + idxName, msg: "unique index " + idxName + " on a soft-deletable table lacks `WHERE NOT is_deleted` / `WHERE deleted_at IS NULL` (ADR 0027)"})
		}
	}
	return out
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
// Exemptions come from the table itself, never from a list in this test: a
// table that carries an author column under a document-specific name
// (`issued_by_membership_id`, `actor_membership_id`, ...) is audited already,
// and a table with no human author (global, session, infra, event-fed read
// model) says so in its own `COMMENT ON TABLE ... IS 'no-author: <reason>'`.
// A table a later migration drops is not examined.
func TestArch_AuditChainColumnsOnTenantTables(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_AuditChainColumnsOnTenantTables", checkAuditChainColumnsOnTenantTables)
}

func checkAuditChainColumnsOnTenantTables(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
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

	authorColRE := regexp.MustCompile(`(?im)\b[a-z_]*(?:_by_membership_id|actor_membership_id)\b`)
	noAuthorRE := regexp.MustCompile(`(?is)COMMENT\s+ON\s+TABLE\s+([a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*)\s+IS\s+'no-author:\s*([^']+)'`)
	dropTableRE := regexp.MustCompile(`(?is)\bDROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?([a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*)`)

	migs := loadMigrationsIn(t, filepath.Join(root, "migrations"))

	noAuthor := map[string]string{}
	dropped := map[string]bool{}
	for _, m := range migs {
		up, _ := splitGooseUpDown(m.text)
		up = stripSQLComments(up)
		for _, mm := range noAuthorRE.FindAllStringSubmatch(up, -1) {
			noAuthor[strings.ToLower(mm[1])] = strings.TrimSpace(mm[2])
		}
		for _, mm := range dropTableRE.FindAllStringSubmatch(up, -1) {
			dropped[strings.ToLower(mm[1])] = true
		}
	}

	// Self-check: a no-author marker for a table the migrations never create
	// exempts nothing — it just hides the day the table is renamed. Prove each
	// key names a table some migration actually creates.
	createdTables := map[string]bool{}
	for _, m := range migs {
		for _, mm := range tableRE.FindAllStringSubmatch(stripSQLComments(m.text), -1) {
			createdTables[strings.ToLower(mm[1])] = true
		}
	}
	var staleTables []string
	for tbl := range noAuthor {
		if !createdTables[tbl] {
			staleTables = append(staleTables, tbl)
		}
	}
	slices.Sort(staleTables)
	for _, s := range staleTables {
		out = append(out, finding{key: "migrations:" + s, msg: s + " — no-author marker on a table no migration creates; it exempts nothing"})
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
			if _, exempt := noAuthor[table]; exempt || dropped[table] || authorColRE.MatchString(body) {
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

	for _, v := range violations {
		out = append(out, finding{key: migrationKey(v.file) + ":" + v.table, msg: fmt.Sprintf("%s — table %s lacks created_by_membership_id (no CREATE TABLE column + no later ALTER TABLE ADD COLUMN)", v.file, v.table)})
	}
	return out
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
	runGate(t, "TestArch_SqlcQueriesParameterized", checkSqlcQueriesParameterized)
}

func checkSqlcQueriesParameterized(t *testing.T, root, _ string) []finding {
	t.Helper()
	templateRE := regexp.MustCompile(`\$\{[^}]+\}`)
	var out []finding
	walkFilesByExt(t, filepath.Join(root, "internal"), ".sql", func(path string, src []byte) {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatalf("rel %s: %v", path, err)
		}
		rel = filepath.ToSlash(rel)
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || mod == "architecture" || !under(rest, "adapters/sql") {
			return
		}
		if m := templateRE.FindString(string(src)); m != "" {
			out = append(out, finding{key: rel, msg: "Go-template interpolation " + m + "; sqlc queries use $1, $2, ..."})
		}
	})
	return out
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
	runGate(t, "TestArch_NoDropTableWithoutADRRef", checkNoDropTableWithoutADRRef)
}

func checkNoDropTableWithoutADRRef(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	dropRE := regexp.MustCompile(`(?i)\bDROP\s+TABLE\b`)
	adrRE := regexp.MustCompile(`ADR\s*\d{4}`)

	type violation struct{ file string }
	var violations []violation

	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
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

	for _, v := range violations {
		out = append(out, finding{key: migrationKey(v.file), msg: fmt.Sprintf("%s — DROP TABLE without ADR reference", v.file)})
	}
	return out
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
	runGate(t, "TestArch_PgTrgmExtensionDeclared", checkPgTrgmExtensionDeclared)
}

func checkPgTrgmExtensionDeclared(t *testing.T, root, _ string) []finding {
	t.Helper()
	usesTrgm := false
	declaresTrgm := false
	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
		if strings.Contains(strings.ToLower(m.text), "gin_trgm_ops") {
			usesTrgm = true
		}
		if regexp.MustCompile(`(?i)CREATE\s+EXTENSION\s+(IF\s+NOT\s+EXISTS\s+)?pg_trgm`).MatchString(m.text) {
			declaresTrgm = true
		}
	}
	if usesTrgm && !declaresTrgm {
		return []finding{{key: "migrations:pg_trgm", msg: "migrations use gin_trgm_ops but no CREATE EXTENSION pg_trgm is declared"}}
	}
	return nil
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
	runGate(t, "TestArch_NoTextWhereVarcharSufficient", checkNoTextWhereVarcharSufficient)
}

func checkNoTextWhereVarcharSufficient(t *testing.T, root, _ string) []finding {
	t.Helper()
	// Match `<col-name> text` shape where the col ends in _code|_slug|_kind.
	badRE := regexp.MustCompile(`(?im)\b(\w+(?:_code|_slug|_kind))\s+text\b`)

	// A column a later migration retypes (ALTER COLUMN ... TYPE varchar(N)) is judged by its final type.
	retypeRE := regexp.MustCompile(`(?is)\bALTER\s+COLUMN\s+"?([a-z_][a-z0-9_]*)"?\s+(?:SET\s+DATA\s+)?TYPE\s+(?:varchar|character\s+varying|char|character)\b`)

	type violation struct {
		file  string
		table string
		col   string
	}
	var violations []violation

	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
		up, _ := splitGooseUpDown(m.text)
		for stmt := range strings.SplitSeq(stripSQLComments(up), ";") {
			src := fkStatementTableRE.FindStringSubmatch(stmt)
			if src == nil {
				continue
			}
			table := strings.ToLower(src[1] + "." + src[2])
			for _, mm := range badRE.FindAllStringSubmatch(stmt, -1) {
				violations = append(violations, violation{file: m.path, table: table, col: strings.ToLower(mm[1])})
			}
			for _, mm := range retypeRE.FindAllStringSubmatch(stmt, -1) {
				col := strings.ToLower(mm[1])
				violations = slices.DeleteFunc(violations, func(v violation) bool { return v.table == table && v.col == col })
			}
		}
	}

	var out []finding
	for _, v := range violations {
		out = append(out, finding{key: migrationKey(v.file) + ":" + v.table + "." + v.col, msg: "column " + v.col + " typed bare text; _code/_slug/_kind columns are bounded, use varchar(N)"})
	}
	return out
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
	runGate(t, "TestArch_MigrationUsesStatementBegin", checkMigrationUsesStatementBegin)
}

func checkMigrationUsesStatementBegin(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file string
		line int
	}
	var violations []violation

	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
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
	for _, v := range violations {
		out = append(out, finding{key: migrationKey(v.file), msg: fmt.Sprintf("%s:%d — multi-statement DDL missing +goose StatementBegin/End wrapper", filepath.Base(v.file), v.line)})
	}
	return out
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
	runGate(t, "TestArch_NoNestedTransactionsInMigrations", checkNoNestedTransactionsInMigrations)
}

func checkNoNestedTransactionsInMigrations(t *testing.T, root, _ string) []finding {
	t.Helper()
	// Bare BEGIN; on its own line (any leading whitespace). Excludes
	// inline BEGIN inside DO blocks where it's PL/pgSQL syntax.
	bareBeginRE := regexp.MustCompile(`(?im)^\s*BEGIN\s*;\s*$`)
	bareCommitRE := regexp.MustCompile(`(?im)^\s*COMMIT\s*;\s*$`)

	var out []finding
	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
		body := stripSQLComments(m.text)
		if bareBeginRE.MatchString(body) || bareCommitRE.MatchString(body) {
			out = append(out, finding{key: migrationKey(m.path), msg: "declares explicit BEGIN/COMMIT; goose already wraps a migration in a transaction (ADR 0005)"})
		}
	}
	return out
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
	runGate(t, "TestArch_NoDropColumnWithoutADRRef", checkNoDropColumnWithoutADRRef)
}

func checkNoDropColumnWithoutADRRef(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	dropRE := regexp.MustCompile(`(?i)DROP\s+COLUMN`)
	adrRE := regexp.MustCompile(`(?i)ADR[\s-]?\d{3,4}`)

	var violations []string
	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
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
	for _, v := range violations {
		out = append(out, finding{key: "migrations/" + v, msg: v + " — DROP COLUMN without ADR reference (paper-trail required)"})
	}
	return out
}

// ----------------------------------------------------------------------------
// B4: TestArch_NoDropConstraintWithoutADRRef
// ----------------------------------------------------------------------------
//
// Same canon as B3 but for DROP CONSTRAINT: removing FKs / unique
// indexes / check constraints is invariant-breaking — must cite ADR.
func TestArch_NoDropConstraintWithoutADRRef(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoDropConstraintWithoutADRRef", checkNoDropConstraintWithoutADRRef)
}

func checkNoDropConstraintWithoutADRRef(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	dropRE := regexp.MustCompile(`(?i)DROP\s+CONSTRAINT`)
	adrRE := regexp.MustCompile(`(?i)ADR[\s-]?\d{3,4}`)

	var violations []string
	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
		up, _ := splitGooseUpDown(m.text)
		stripped := stripSQLComments(up)
		if !dropRE.MatchString(stripped) {
			continue
		}
		if !adrRE.MatchString(m.text) {
			violations = append(violations, filepath.Base(m.path))
		}
	}
	for _, v := range violations {
		out = append(out, finding{key: "migrations/" + v, msg: v + " — DROP CONSTRAINT without ADR reference (paper-trail required)"})
	}
	return out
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
	runGate(t, "TestArch_DataLiftHasRollbackPath", checkDataLiftHasRollbackPath)
}

func checkDataLiftHasRollbackPath(t *testing.T, root, ext string) []finding {
	t.Helper()
	liftRE := regexp.MustCompile(`(?is)INSERT\s+INTO\s+\S+\s*\([^)]*\)\s*SELECT`)

	var out []finding
	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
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
			out = append(out, finding{key: migrationKey(m.path), msg: filepath.Base(m.path) + ": migration data-lift has no rollback path in Down section (silent data loss on revert)"})
		}
	}
	return out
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
	runGate(t, "TestArch_ConcurrentIndexOnHotTables", checkConcurrentIndexOnHotTables)
}

func checkConcurrentIndexOnHotTables(t *testing.T, root, ext string) []finding {
	t.Helper()
	migs := migrationSources(loadMigrationsIn(t, filepath.Join(root, "migrations")))
	hot := hotTablesOf(migs)
	if len(hot) == 0 {
		return nil
	}
	var out []finding
	for _, b := range hotIndexViolations(migs, hot) {
		out = append(out, finding{key: "migrations/" + strings.ReplaceAll(b, ": ", ":"), msg: "CREATE INDEX on hot-table missing CONCURRENTLY (would lock writers): " + b})
	}
	return out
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
