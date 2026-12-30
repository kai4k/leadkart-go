// file_names_arch_test.go — a file name read on its own says what is in the file.
//
// Go guides are silent on file names beyond "a maintainer can tell which file holds
// something", and discourage util/helper/common. Role names of the module layout
// (repository.go, events.go, http.go, ...) stay allowed. A machine cannot judge
// meaning, so this gate only refuses words and names already found to say nothing.

package architecture_test

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestArch_FileNamesSayContents refuses file names that say nothing about the contents.
func TestArch_FileNamesSayContents(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_FileNamesSayContents", checkFileNamesSayContents)
}

// vagueWord matches a filler word, or a batch letter or round number, anywhere in a name.
var vagueWord = regexp.MustCompile(`^(helpers?|utils?|misc|extra|stuff|iz|[a-z]|round\d+)$`)

// vagueNames are whole file names that hide their subject.
var vagueNames = nameSet(`
	requests.go requests.sql services.go platform.go clock.go deps.go reservation_deps.go views.go
	cursors.go convert.go conversion.go refusals.go codes.go bases.go counter.go switched_off.go
	limiters.go full_body.go tail.go tail.sql tailtest.sql reads.go edit.go assign.go ownerseed.go
	inbox.sql summary.sql corrections.sql reviews.sql policy.sql catalogue.sql audit.sql settings.sql
	written.sql defaults.json inventory.md seed.sql stub.sql reports.sql home_facts.sql
	home_facts_pg.go completeness.sql completeness_counts.sql completeness_counts_pg.go
	handover.sql assignment_history.sql policy_replica.sql saga_stall.sql export_counts.sql
	lead_depth.go http_depth.go depth.go billing.go balances_pg.go stock_columns.go invoice_blocks.go
	list_reader_pg.go readers_pg.go document_readers_pg.go repository_pg.go person_platform.go
	user_authz.go authority_support.go identity_facts.go guard_eviction.go login_parity.go
	main_helpers.go membership_rank.go
`)

func nameSet(list string) map[string]bool {
	set := map[string]bool{}
	for _, n := range strings.Fields(list) {
		set[n] = true
	}
	return set
}

func checkFileNamesSayContents(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".claude", ".worktrees", ".superpowers", "graphify-out", "node_modules", "testdata", "db", "migrations":
				if path != root {
					return filepath.SkipDir
				}
			}
			return nil
		}
		name := d.Name()
		if ext == fixtureExt {
			name = strings.TrimSuffix(name, ".txt")
		}
		if name == "want.txt" || name == "unwanted.txt" {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		key := pathToSlash(filepath.Join(filepath.Dir(rel), name))
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		switch {
		case vagueNames[name]:
			out = append(out, finding{key: key, msg: name + " does not say what it holds"})
		case strings.HasPrefix(key, "docs/plans/tdl-ledger/") && !strings.HasSuffix(name, "_test_ledger.md") && name != "README.md":
			out = append(out, finding{key: key, msg: "name a ledger <module>_test_ledger.md"})
		default:
			for _, w := range strings.Split(stem, "_") {
				if vagueWord.MatchString(w) {
					out = append(out, finding{key: key, msg: "the word " + w + " says nothing"})
					break
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}
