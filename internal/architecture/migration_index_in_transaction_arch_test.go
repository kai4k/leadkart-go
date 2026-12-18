package architecture_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The repository builds an index inside its migration's transaction, under SET LOCAL lock_timeout (ADR 0089 §6, the same early-phase pattern
// as 20260518000001 and 20260603000001), with one exception that TestArch_ConcurrentIndexOnHotTables requires: an index on a table marked
// `-- arch-test:hot-table` is built CONCURRENTLY, which goose can only run outside a transaction (`-- +goose NO TRANSACTION`). So:
//
//   - CONCURRENTLY (create or drop an index) is allowed only on a hot table;
//   - NO TRANSACTION is allowed only in a migration whose every statement is such a concurrent index build or drop (nothing else may lose
//     its transaction);
//   - a CONCURRENTLY statement needs NO TRANSACTION (goose would run it in a transaction and Postgres refuse it).
//
// No table carries the mark today, so every migration builds in its transaction; the first hot table makes the exception live, and the
// two gates are held together by TestMigrationIndexes_BothGatesAgreeOnTheTwoPractices.

// migrationSource is one migration's path and text.
type migrationSource struct{ path, text string }

func migrationSources(in []struct{ path, text string }) []migrationSource {
	out := make([]migrationSource, len(in))
	for i, m := range in {
		out[i] = migrationSource{m.path, m.text}
	}
	return out
}

var (
	createTableRE = regexp.MustCompile(`(?im)^\s*CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([\w.]+)`)
	createIndexRE = regexp.MustCompile(`(?i)CREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(\w+)\s+ON\s+([\w.]+)`)
	// a concurrent statement: CREATE [UNIQUE] INDEX CONCURRENTLY [IF NOT EXISTS] name ON table ..., DROP INDEX CONCURRENTLY [IF EXISTS] [schema.]name
	concurrentCreateRE = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:UNIQUE\s+)?INDEX\s+CONCURRENTLY\s+(?:IF\s+NOT\s+EXISTS\s+)?(\w+)\s+ON\s+([\w.]+)`)
	concurrentDropRE   = regexp.MustCompile(`(?is)^\s*DROP\s+INDEX\s+(?:IF\s+EXISTS\s+)?CONCURRENTLY\s+(?:IF\s+EXISTS\s+)?(?:\w+\.)?(\w+)\s*$`)
	concurrentlyRE     = regexp.MustCompile(`(?i)\bCONCURRENTLY\b`)
	noTransactionRe    = regexp.MustCompile(`(?im)^\s*--\s*\+goose\s+NO\s+TRANSACTION\b`)
)

const hotMarker = "arch-test:hot-table"

// hotTablesOf is the set of tables whose CREATE TABLE carries the hot-table marker on one of the 4 lines before it.
func hotTablesOf(migs []migrationSource) map[string]struct{} {
	hot := map[string]struct{}{}
	for _, m := range migs {
		lines := strings.Split(m.text, "\n")
		for i, ln := range lines {
			mm := createTableRE.FindStringSubmatch(ln)
			if mm == nil {
				continue
			}
			for j := i - 1; j >= 0 && j > i-5; j-- {
				if strings.Contains(lines[j], hotMarker) {
					hot[strings.ToLower(mm[1])] = struct{}{}
					break
				}
			}
		}
	}
	return hot
}

// hotIndexViolations names each CREATE INDEX on a hot table that is not CONCURRENTLY (what TestArch_ConcurrentIndexOnHotTables refuses).
func hotIndexViolations(migs []migrationSource, hot map[string]struct{}) []string {
	var bad []string
	for _, m := range migs {
		for _, mm := range createIndexRE.FindAllStringSubmatch(m.text, -1) {
			tbl := strings.ToLower(mm[2])
			if _, ok := hot[tbl]; !ok {
				continue
			}
			if !strings.Contains(strings.ToUpper(mm[0]), "CONCURRENTLY") {
				bad = append(bad, filepath.Base(m.path)+": "+mm[1]+" on "+tbl)
			}
		}
	}
	return bad
}

// outOfTransactionIndexWork names what in the migrations builds an index outside its transaction against the practice above.
func outOfTransactionIndexWork(migs []migrationSource) []string {
	hot := hotTablesOf(migs)
	tableOfIndex := map[string]string{} // an index's table, from every CREATE INDEX of every migration (a DROP names no table)
	for _, m := range migs {
		for _, mm := range createIndexRE.FindAllStringSubmatch(stripSQLComments(m.text), -1) {
			tableOfIndex[strings.ToLower(mm[1])] = strings.ToLower(mm[2])
		}
	}
	isHot := func(table string) bool { _, ok := hot[strings.ToLower(table)]; return ok }
	var out []string
	for _, m := range migs {
		name := filepath.Base(m.path)
		code := stripSQLComments(m.text)
		noTx := noTransactionRe.MatchString(m.text)
		concurrentOnly := true // every statement is a concurrent index build or drop on a hot table
		concurrent := false
		for stmt := range strings.SplitSeq(code, ";") {
			stmt = strings.TrimSpace(stmt)
			if stmt == "" {
				continue
			}
			switch {
			case concurrentCreateRE.MatchString(stmt):
				concurrent = true
				if c := concurrentCreateRE.FindStringSubmatch(stmt); !isHot(c[2]) {
					out = append(out, name+": CREATE INDEX CONCURRENTLY "+c[1]+" on "+c[2]+", which is no hot table")
					concurrentOnly = false
				}
			case concurrentDropRE.MatchString(stmt):
				concurrent = true
				if c := concurrentDropRE.FindStringSubmatch(stmt); !isHot(tableOfIndex[strings.ToLower(c[1])]) {
					out = append(out, name+": DROP INDEX CONCURRENTLY "+c[1]+", of no hot table")
					concurrentOnly = false
				}
			case concurrentlyRE.MatchString(stmt):
				concurrent = true
				out = append(out, name+": a CONCURRENTLY statement that is no index build or drop of a hot table: "+firstWords(stmt))
				concurrentOnly = false
			default:
				concurrentOnly = false
			}
		}
		switch {
		case noTx && !concurrentOnly:
			out = append(out, name+": NO TRANSACTION in a migration with a statement that is not a concurrent index build or drop on a hot table")
		case concurrent && !noTx && concurrentOnly:
			out = append(out, name+": CONCURRENTLY without -- +goose NO TRANSACTION (goose runs it in a transaction, which Postgres refuses)")
		case concurrent && !noTx:
			out = append(out, name+": CONCURRENTLY beside statements that keep the transaction, which it cannot run in: its own migration")
		}
	}
	return out
}

func firstWords(s string) string {
	f := strings.Fields(s)
	return strings.Join(f[:min(len(f), 6)], " ")
}

func TestMigrationIndexes_BuildInTheirTransactionOrOnAHotTableConcurrently(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(migrationsDir(t), "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("migrations: %v (%d)", err, len(files))
	}
	slices.Sort(files)
	var migs []migrationSource
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		migs = append(migs, migrationSource{f, string(src)})
	}
	for _, v := range outOfTransactionIndexWork(migs) {
		t.Errorf("%s (the repo builds indexes in their transaction; only a hot table's are concurrent)", v)
	}
}

// Both practices hold together: a hot table's index is concurrent in its own NO TRANSACTION migration, which both this gate and
// TestArch_ConcurrentIndexOnHotTables accept; the plants below each break one of them.
func TestMigrationIndexes_BothGatesAgreeOnTheTwoPractices(t *testing.T) {
	t.Parallel()
	const hot = "-- arch-test:hot-table\nCREATE TABLE crm.events (id uuid PRIMARY KEY, at timestamptz);\n"
	const cold = "CREATE TABLE crm.notes (id uuid PRIMARY KEY, body text);\n"
	mig := func(name, text string) migrationSource { return migrationSource{path: name, text: text} }
	for name, tc := range map[string]struct {
		migs        []migrationSource
		thisGate    int // findings of outOfTransactionIndexWork
		existingGat int // findings of hotIndexViolations
	}{
		"an in-transaction index on a cold table": {[]migrationSource{mig("1.sql", cold), mig("2.sql", "SET LOCAL lock_timeout = '5s';\nCREATE INDEX i ON crm.notes (body);")}, 0, 0},
		"a hot table's concurrent index in its own NO TRANSACTION migration": {[]migrationSource{mig("1.sql", hot),
			mig("2.sql", "-- +goose NO TRANSACTION\n-- +goose Up\nCREATE INDEX CONCURRENTLY i ON crm.events (at);\n-- +goose Down\nDROP INDEX CONCURRENTLY i;")}, 0, 0},
		"the same with IF NOT EXISTS and a unique index": {[]migrationSource{mig("1.sql", hot),
			mig("2.sql", "-- +goose NO TRANSACTION\nCREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS j ON crm.events (id);")}, 0, 0},
		"a hot table's in-transaction index (the existing gate refuses it)": {[]migrationSource{mig("1.sql", hot), mig("2.sql", "CREATE INDEX i ON crm.events (at);")}, 0, 1},
		"a concurrent index on a cold table":                                {[]migrationSource{mig("1.sql", cold), mig("2.sql", "-- +goose NO TRANSACTION\nCREATE INDEX CONCURRENTLY i ON crm.notes (body);")}, 1, 0},
		"NO TRANSACTION beside another statement": {[]migrationSource{mig("1.sql", hot),
			mig("2.sql", "-- +goose NO TRANSACTION\nCREATE INDEX CONCURRENTLY i ON crm.events (at);\nALTER TABLE crm.events ADD COLUMN x int;")}, 1, 0},
		"NO TRANSACTION with no concurrent statement": {[]migrationSource{mig("1.sql", cold), mig("2.sql", "-- +goose NO TRANSACTION\nCREATE INDEX i ON crm.notes (body);")}, 1, 0},
		"CONCURRENTLY without NO TRANSACTION":         {[]migrationSource{mig("1.sql", hot), mig("2.sql", "CREATE INDEX CONCURRENTLY i ON crm.events (at);")}, 1, 0},
		"a concurrent drop of a cold table's index": {[]migrationSource{mig("1.sql", cold), mig("2.sql", "CREATE INDEX i ON crm.notes (body);"),
			mig("3.sql", "-- +goose NO TRANSACTION\nDROP INDEX CONCURRENTLY i;")}, 1, 0},
		"a concurrent drop of a hot table's index": {[]migrationSource{mig("1.sql", hot), mig("2.sql", "-- +goose NO TRANSACTION\nCREATE INDEX CONCURRENTLY i ON crm.events (at);"),
			mig("3.sql", "-- +goose NO TRANSACTION\nDROP INDEX CONCURRENTLY i;")}, 0, 0},
		"a schema-qualified concurrent drop of a hot table's index": {[]migrationSource{mig("1.sql", hot), mig("2.sql", "-- +goose NO TRANSACTION\nCREATE INDEX CONCURRENTLY i ON crm.events (at);"),
			mig("3.sql", "-- +goose NO TRANSACTION\nDROP INDEX CONCURRENTLY IF EXISTS crm.i;")}, 0, 0},
		"a schema-qualified concurrent drop of a cold table's index": {[]migrationSource{mig("1.sql", cold), mig("2.sql", "CREATE INDEX i ON crm.notes (body);"),
			mig("3.sql", "-- +goose NO TRANSACTION\nDROP INDEX CONCURRENTLY crm.i;")}, 1, 0},
		"a hot table's migration: concurrent create Up, qualified concurrent drop Down": {[]migrationSource{mig("1.sql", hot),
			mig("2.sql", "-- +goose NO TRANSACTION\n-- +goose Up\nCREATE INDEX CONCURRENTLY IF NOT EXISTS idx_events_at ON crm.events (at);\n-- +goose Down\nDROP INDEX CONCURRENTLY IF EXISTS crm.idx_events_at;")}, 0, 0},
		"REINDEX CONCURRENTLY": {[]migrationSource{mig("1.sql", hot), mig("2.sql", "-- +goose NO TRANSACTION\nREINDEX TABLE CONCURRENTLY crm.events;")}, 1, 0},
		"a comment that says so": {[]migrationSource{mig("1.sql", cold),
			mig("2.sql", "-- not CONCURRENTLY, no NO TRANSACTION\nCREATE INDEX i ON crm.notes (body);")}, 0, 0},
	} {
		if got := outOfTransactionIndexWork(tc.migs); (len(got) > 0) != (tc.thisGate > 0) {
			t.Errorf("%s: findings of the in-transaction gate %v, want it to refuse: %v", name, got, tc.thisGate > 0)
		}
		if got := len(hotIndexViolations(tc.migs, hotTablesOf(tc.migs))); got != tc.existingGat {
			t.Errorf("%s: %d findings of the hot-table gate, want %d", name, got, tc.existingGat)
		}
	}
}
