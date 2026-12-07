// refresh_families_kept_arch_test.go - ADR 0079: a company-choice token is used once because it
// carries the number of refresh families the person ever opened. That number only grows while no
// family row is ever deleted; a retention purge of revoked families would let an old token be
// current again (A-B-A). Review T7 M3.

package architecture_test

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// familyDelete finds SQL that removes refresh-family rows: a DELETE from the table or a TRUNCATE
// naming it.
var familyDelete = regexp.MustCompile(`(?is)\bDELETE\s+FROM\s+(?:"?identity"?\.)?"?refresh_token_families"?\b|\bTRUNCATE\b[^;]*\brefresh_token_families\b`)

// TestArch_RefreshFamilies_AreNeverDeleted asserts that no shipped SQL (sqlc queries, migrations
// going up, or a query string in Go) deletes or truncates identity.refresh_token_families, and that
// the family repository has no delete method. The company-choice token's single use rests on it
// (`refreshtoken.Repository.CountForPerson`). A migration's down section may drop the table.
//
// arch-test:no-negative-fixture — assertion target is the shipping SQL and Go sources; the
// pattern's own positive cases are checked in-line below.
func TestArch_RefreshFamilies_AreNeverDeleted(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"DELETE FROM identity.refresh_token_families WHERE revoked_at < $1",
		"delete from refresh_token_families",
		"TRUNCATE identity.refresh_tokens, identity.refresh_token_families",
	} {
		if !familyDelete.MatchString(s) {
			t.Fatalf("the pattern misses %q", s)
		}
	}
	root := repoRootDir(t)
	for _, dir := range []string{"internal", "cmd", "migrations"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if strings.HasSuffix(p, "_test.go") || (!strings.HasSuffix(p, ".sql") && !strings.HasSuffix(p, ".go")) {
				return nil
			}
			src := mustReadFile(t, p)
			if strings.HasSuffix(p, ".sql") {
				src, _, _ = strings.Cut(src, "-- +goose Down") // a down migration may drop the table
			}
			if m := familyDelete.FindString(src); m != "" {
				t.Errorf("%s deletes refresh families (%q): they are revoked, never deleted; the company-choice token's single use counts them (ADR 0079)", p, m)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	repo := mustReadFile(t, filepath.Join(root, "internal/identity/domain/refreshtoken/repository.go"))
	if m := regexp.MustCompile(`(?m)^\s+(Delete|Remove|Purge)[A-Za-z]*\(`).FindString(repo); m != "" {
		t.Errorf("refreshtoken.Repository has %q: families are revoked, never deleted (ADR 0079)", strings.TrimSpace(m))
	}
}
