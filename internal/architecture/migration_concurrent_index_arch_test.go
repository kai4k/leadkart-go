package architecture_test

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// An index added to, or dropped from, a table that the same migration does not create is built
// CONCURRENTLY, so it never holds writers off a table with rows in it (owner, 2026-12-27). There is no
// list of hot tables to keep. Such a migration runs with -- +goose NO TRANSACTION and holds nothing
// else, and each section drops the index IF EXISTS before creating it: a failed concurrent build
// leaves an invalid index that IF NOT EXISTS would keep.
//
// ON ONLY a partitioned parent is allowed in a transaction: Postgres refuses CONCURRENTLY there, and
// the statement builds nothing (each partition's index is then built concurrently and attached).

// concurrentIndexCutoff is the last migration on main before this gate: a migration on main is never
// edited, so those are exempt by version.
const concurrentIndexCutoff = "20270101000002"

var (
	createTableRE = regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([\w.]+)`)
	createIndexRE = regexp.MustCompile(`(?i)\bCREATE\s+(?:UNIQUE\s+)?INDEX\s+(CONCURRENTLY\s+)?(IF\s+NOT\s+EXISTS\s+)?(?:(\w+)\s+)??ON\s+(ONLY\s+)?([\w.]+)`)
	dropIndexRE   = regexp.MustCompile(`(?i)\bDROP\s+INDEX\s+(CONCURRENTLY\s+)?(IF\s+EXISTS\s+)?(?:\w+\.)?(\w+)`)
	// a constraint that builds its own index; USING INDEX takes one already built
	addIndexConstraintRE = regexp.MustCompile(`(?is)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?([\w.]+)\s.*?\bADD\b[^,]*?\b(?:UNIQUE|PRIMARY\s+KEY|EXCLUDE)\b(\s+USING\s+INDEX\b)?`)
	// a Down guard that only refuses; it may share a NO TRANSACTION migration
	downGuardRE     = regexp.MustCompile(`(?is)\bDO\s+\$guard\$.*?\$guard\$`)
	noTransactionRE = regexp.MustCompile(`(?im)^\s*--\s*\+goose\s+NO\s+TRANSACTION\b`)
	concurrentlyRE  = regexp.MustCompile(`(?i)\bCONCURRENTLY\b`)
)

func TestArch_IndexesOnExistingTablesAreConcurrent(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_IndexesOnExistingTablesAreConcurrent", checkIndexesOnExistingTablesAreConcurrent)
}

func checkIndexesOnExistingTablesAreConcurrent(t *testing.T, root, _ string) []finding {
	t.Helper()
	migs := loadMigrationsIn(t, filepath.Join(root, "migrations"))
	tableOfIndex := map[string]string{} // a DROP INDEX names no table
	for _, m := range migs {
		for _, c := range createIndexRE.FindAllStringSubmatch(stripSQLComments(m.text), -1) {
			tableOfIndex[strings.ToLower(c[3])] = strings.ToLower(c[5])
		}
	}
	var out []finding
	for _, m := range migs {
		version, _, _ := strings.Cut(filepath.Base(m.path), "_")
		if version <= concurrentIndexCutoff {
			continue
		}
		report := func(what, why string) {
			out = append(out, finding{key: migrationKey(m.path) + ":" + what, msg: filepath.Base(m.path) + ": " + what + " " + why})
		}
		created := map[string]bool{}
		for _, c := range createTableRE.FindAllStringSubmatch(stripSQLComments(m.text), -1) {
			created[strings.ToLower(c[1])] = true
		}
		noTx := noTransactionRE.MatchString(m.text)
		up, down := splitGooseUpDown(m.text)
		for _, section := range []string{up, down} {
			dropped := map[string]bool{} // indexes this section has already dropped IF EXISTS, concurrently
			for stmt := range strings.SplitSeq(downGuardRE.ReplaceAllString(stripSQLComments(section), ""), ";") {
				create, drop := createIndexRE.FindStringSubmatch(stmt), dropIndexRE.FindStringSubmatch(stmt)
				switch {
				case create != nil:
					name, table := strings.ToLower(create[3]), strings.ToLower(create[5])
					concurrent := create[1] != ""
					if !concurrent && create[4] == "" && !created[table] {
						report(name, "is built on "+table+" without CONCURRENTLY")
					}
					if concurrent && create[2] != "" {
						report(name, "is created IF NOT EXISTS, which keeps the invalid index of a failed build")
					}
					if concurrent && !dropped[name] {
						report(name, "is not dropped IF EXISTS first, so the migration cannot be run again after a failed build")
					}
				case drop != nil:
					name := strings.ToLower(drop[3])
					concurrent := drop[1] != ""
					if !concurrent && !created[tableOfIndex[name]] {
						report(name, "is dropped without CONCURRENTLY")
					}
					if concurrent && drop[2] == "" {
						report(name, "is dropped without IF EXISTS, so the migration cannot be run again")
					}
					dropped[name] = concurrent && drop[2] != ""
				default:
					if c := addIndexConstraintRE.FindStringSubmatch(stmt); c != nil && c[2] == "" && !created[strings.ToLower(c[1])] {
						report(strings.ToLower(c[1]), "gets a constraint that builds its index in the transaction: build it CONCURRENTLY, then ADD CONSTRAINT ... USING INDEX")
					}
				}
				isIndexWork := create != nil && create[1] != "" || drop != nil && drop[1] != ""
				switch {
				case concurrentlyRE.MatchString(stmt) && !noTx:
					report("no-transaction", "is missing: CONCURRENTLY cannot run in a transaction")
				case noTx && strings.TrimSpace(stmt) != "" && !isIndexWork:
					report("no-transaction", "covers a statement that is no concurrent index build or drop, which loses its transaction")
				}
			}
		}
	}
	return out
}
